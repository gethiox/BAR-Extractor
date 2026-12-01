package mapx

import (
	"fmt"
	"image"
	"image/color"
	"log"
	"math"
	"path/filepath"
	"sort"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/img"
	"github.com/gethiox/BAR-Extractor/internal/scene"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
)

type ExportOptions struct {
	Scale        float64
	TextureLevel int // 0 = full (1 texel / elmo), 1 = half, ...
	MeshStep     int // heightmap sampling step (1 = full resolution)
	Features     bool
	Splats       bool
	Water        bool
	MetalSpots   bool
	Units        bool // place static units from featureplacer unit lists
	Skirt        bool // close the terrain sides down to a base (block look)
	Verbose      bool
}

// Exporter builds a map scene.
type Exporter struct {
	M      *Map
	G      *game.Game // optional (unit wrecks / gaia units)
	UX     *unitexport.Exporter
	Opt    ExportOptions
	TexDir string
}

func (e *Exporter) center() (float64, float64) {
	return float64(e.M.SMF.MapX*e.M.SMF.SquareSize) / 2, float64(e.M.SMF.MapY*e.M.SMF.SquareSize) / 2
}

// toBlender converts engine world coordinates to Blender space (map
// centered on the origin).
func (e *Exporter) toBlender(x, y, z float64) [3]float64 {
	cx, cz := e.center()
	s := e.Opt.Scale
	return [3]float64{(x - cx) * s, -(z - cz) * s, y * s}
}

func (e *Exporter) saveImage(b *unitexport.Build, name string, im image.Image, colorspace string) int {
	p := filepath.Join(e.TexDir, name)
	if err := img.SavePNG(p, im); err != nil {
		log.Printf("warning: %s: %v", name, err)
		return -1
	}
	return b.Image(name, p, colorspace)
}

func (e *Exporter) resourceImage(b *unitexport.Build, key, outName string) int {
	p := e.M.Resource(key)
	if p == "" {
		return -1
	}
	data, err := e.M.FS.Read(p)
	if err != nil {
		return -1
	}
	im, err := img.Decode(p, data)
	if err != nil {
		log.Printf("warning: %s: %v", p, err)
		return -1
	}
	return e.saveImage(b, outName, im, "Non-Color")
}

// Build fills the scene.
func (e *Exporter) Build(b *unitexport.Build) error {
	m := e.M
	s := m.SMF
	sc := e.Opt.Scale
	W := float64(s.MapX * s.SquareSize)
	H := float64(s.MapY * s.SquareSize)
	mapColl := "map " + m.Name
	b.Collection(mapColl, "")

	// ---- diffuse
	smts, err := m.SMTFiles()
	if err != nil {
		return err
	}
	if e.Opt.Verbose {
		log.Printf("assembling %dx%d texture (level %d)", s.MapX*8>>e.Opt.TextureLevel, s.MapY*8>>e.Opt.TextureLevel, e.Opt.TextureLevel)
	}
	diffuse, err := s.AssembleTexture(smts, e.Opt.TextureLevel)
	if err != nil {
		return err
	}
	images := map[string]int{}
	images["diffuse"] = e.saveImage(b, "diffuse.png", diffuse, "Non-Color")
	diffuse = nil
	if mm, err := s.MinimapImage(); err == nil {
		e.saveImage(b, "minimap.png", mm, "sRGB")
	}
	// ---- auxiliary map-wide textures
	params := map[string]float64{"map_w": W, "map_h": H, "scale": sc, "gamma": 2.2}
	if i := e.resourceImage(b, "specularTex", "specular.png"); i >= 0 {
		images["specular"] = i
	}
	if e.Opt.Splats {
		if i := e.resourceImage(b, "detailNormalTex", "detail_normals.png"); i >= 0 {
			images["blend_normals"] = i
		}
		dnts := 0
		for k := 1; k <= 4; k++ {
			if i := e.resourceImage(b, fmt.Sprintf("splatDetailNormalTex%d", k), fmt.Sprintf("splat_dnts%d.png", k)); i >= 0 {
				images[fmt.Sprintf("dnts%d", k)] = i
				dnts++
			}
		}
		if i := e.resourceImage(b, "splatDistrTex", "splat_distribution.png"); i >= 0 {
			images["splat_distr"] = i
		}
		if dnts == 0 {
			if i := e.resourceImage(b, "splatDetailTex", "splat_detail.png"); i >= 0 {
				images["splat_detail"] = i
			}
		}
		if i := e.resourceImage(b, "detailTex", "detail.png"); i >= 0 {
			images["detail"] = i
		}
		sp := m.Info.Sub("splats")
		scales := sp.Sub("texscales").Array()
		mults := sp.Sub("texmults").Array()
		for k := 0; k < 4; k++ {
			params[fmt.Sprintf("tex_scale%d", k+1)] = 0.02
			params[fmt.Sprintf("tex_mult%d", k+1)] = 1
			if k < len(scales) {
				params[fmt.Sprintf("tex_scale%d", k+1)] = toF(scales[k], 0.02)
			}
			if k < len(mults) {
				params[fmt.Sprintf("tex_mult%d", k+1)] = toF(mults[k], 1)
			}
		}
		res := m.Info.Sub("resources")
		if res.Bool("splatdetailnormaldiffusealpha") {
			params["dnts_diffuse_alpha"] = 1
		}
	}
	terrainMat := b.Material(scene.Material{Name: "BAR Terrain " + m.Name, Kind: "terrain", Color: -1, Other: -1, Normal: -1, Images: images, Params: params})

	// ---- terrain mesh
	step := max(1, e.Opt.MeshStep)
	gw := s.MapX/step + 1
	gh := s.MapY/step + 1
	heights := make([]float32, gw*gh)
	for z := 0; z < gh; z++ {
		for x := 0; x < gw; x++ {
			heights[z*gw+x] = float32(s.Height(x*step, z*step) * sc)
		}
	}
	tl := e.toBlender(0, 0, 0)
	terrain := &scene.Object{
		Name: "terrain", Kind: "mesh", Collection: mapColl,
		Mesh: &scene.Mesh{
			Name:      "terrain_" + m.Name,
			Materials: []int{terrainMat},
			Grid:      &scene.Grid{W: gw, H: gh, Spacing: float64(s.SquareSize*step) * sc, Heights: b.Blob.F32(heights)},
			Smooth:    true,
		},
		Location: [3]float64{tl[0], tl[1], 0}, Scale: scene.One3(),
		Props: map[string]any{"bar_map": m.Name, "map_size_elmos": []float64{W, H}, "min_height": s.MinH, "max_height": s.MaxH},
	}
	b.M.Objects = append(b.M.Objects, terrain)
	if e.Opt.Skirt {
		sm := b.Material(scene.Material{Name: "BAR Terrain Skirt", Kind: "simple", Color: -1, Other: -1, Normal: -1,
			Vectors: map[string][]float64{"color": {0.09, 0.075, 0.06}}, Params: map[string]float64{"roughness": 0.9}})
		b.M.Objects = append(b.M.Objects, e.skirt(b, heights, gw, gh, step, sm, mapColl))
	}

	// ---- water: Spring tints underwater terrain in the ground shader
	// (absorption by depth) and draws a reflective surface at height 0.
	if e.Opt.Water && s.MinH < 0 {
		wt := m.Info.Sub("water")
		// engine defaults are black (the in-game water renderer adds the
		// colour); maps without water settings get a plausible shallow tint
		defAbs, defBase, defMin := [3]float64{0.006, 0.004, 0.002}, [3]float64{0.35, 0.55, 0.6}, [3]float64{0.03, 0.08, 0.12}
		if len(wt) > 0 {
			defAbs, defBase, defMin = [3]float64{0, 0, 0}, [3]float64{0, 0, 0}, [3]float64{0, 0, 0}
		}
		absorb := vec3(wt.Sub("absorb"), defAbs)
		base := vec3(wt.Sub("basecolor"), defBase)
		surf := vec3(wt.Sub("surfacecolor"), [3]float64{0.75, 0.8, 0.85})
		minc := vec3(wt.Sub("mincolor"), defMin)
		tm := &b.M.Materials[terrainMat]
		tm.Vectors = map[string][]float64{"water_absorb": absorb[:], "water_base": base[:], "water_min": minc[:]}
		tm.Params["water"] = 1
		wm := b.Material(scene.Material{Name: "BAR Water " + m.Name, Kind: "water", Color: -1, Other: -1, Normal: -1,
			Params:  map[string]float64{"alpha": toF(wt["surfacealpha"], 0.3)},
			Vectors: map[string][]float64{"surface": surf[:], "base": base[:]}})
		hw, hh := W/2*sc, H/2*sc
		pos := []float32{float32(-hw), float32(-hh), 0, float32(hw), float32(-hh), 0, float32(hw), float32(hh), 0, float32(-hw), float32(hh), 0}
		b.M.Objects = append(b.M.Objects, &scene.Object{
			Name: "water", Kind: "mesh", Collection: mapColl,
			Mesh:  &scene.Mesh{Name: "water_" + m.Name, Positions: b.Blob.F32(pos), Triangles: b.Blob.U32([]uint32{0, 1, 2, 0, 2, 3}), Materials: []int{wm}},
			Scale: scene.One3(),
		})
	}

	// ---- start positions
	if len(m.Starts) > 0 {
		sc0 := "start positions"
		b.Collection(sc0, mapColl)
		for i, p := range m.Starts {
			loc := e.toBlender(p[0], s.HeightAt(p[0], p[1]), p[1])
			b.M.Objects = append(b.M.Objects, &scene.Object{
				Name: fmt.Sprintf("start_%d", i), Kind: "empty", Collection: sc0, EmptyType: "CONE", EmptySize: 40 * sc,
				Location: loc, Rotation: [3]float64{math.Pi, 0, 0}, Scale: scene.One3(),
				Props: map[string]any{"bar_team": i, "elmo_x": p[0], "elmo_z": p[1]},
			})
		}
	}

	// ---- metal spots
	if e.Opt.MetalSpots && len(s.MetalMap) > 0 {
		spots := metalSpots(s)
		mc := "metal spots"
		b.Collection(mc, mapColl)
		maxMetal := m.Info.Num("maxmetal", 1)
		for i, sp := range spots {
			loc := e.toBlender(sp.x, s.HeightAt(sp.x, sp.z), sp.z)
			b.M.Objects = append(b.M.Objects, &scene.Object{
				Name: fmt.Sprintf("metal_%03d", i), Kind: "empty", Collection: mc, EmptyType: "CIRCLE", EmptySize: 24 * sc,
				Location: loc, Scale: scene.One3(),
				Props: map[string]any{"metal": sp.sum / 255 * maxMetal, "elmo_x": sp.x, "elmo_z": sp.z},
			})
		}
		// metal map image for reference
		mi := image.NewGray(image.Rect(0, 0, s.MapX/2, s.MapY/2))
		copy(mi.Pix, s.MetalMap)
		e.saveImage(b, "metalmap.png", mi, "Non-Color")
	}
	// 16-bit heightmap for reference / displacement workflows
	hm := image.NewGray16(image.Rect(0, 0, s.MapX+1, s.MapY+1))
	for i, v := range s.RawHeights {
		hm.SetGray16(i%(s.MapX+1), i/(s.MapX+1), color.Gray16{Y: v})
	}
	e.saveImage(b, "heightmap.png", hm, "Non-Color")

	// ---- features
	if e.Opt.Features && len(m.Features) > 0 {
		e.addFeatures(b, mapColl)
	}

	// ---- environment
	e.environment(b)
	return nil
}

func vec3(t map[string]any, def [3]float64) [3]float64 {
	arr := []any{}
	for i := 1; i <= 3; i++ {
		if v, ok := t[fmt.Sprint(i)]; ok {
			arr = append(arr, v)
		}
	}
	if len(arr) != 3 {
		return def
	}
	return [3]float64{toF(arr[0], def[0]), toF(arr[1], def[1]), toF(arr[2], def[2])}
}

type spot struct{ x, z, sum float64 }

// metalSpots clusters connected metal map texels (16 elmo resolution).
func metalSpots(s *SMF) []spot {
	w, h := s.MapX/2, s.MapY/2
	seen := make([]bool, w*h)
	var out []spot
	for i := range s.MetalMap {
		if s.MetalMap[i] == 0 || seen[i] {
			continue
		}
		stack := []int{i}
		seen[i] = true
		var sx, sz, sum float64
		for len(stack) > 0 {
			c := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			v := float64(s.MetalMap[c])
			x, z := c%w, c/w
			sx += (float64(x) + 0.5) * 16 * v
			sz += (float64(z) + 0.5) * 16 * v
			sum += v
			for _, d := range [][2]int{{1, 0}, {-1, 0}, {0, 1}, {0, -1}, {1, 1}, {-1, -1}, {1, -1}, {-1, 1}} {
				nx, nz := x+d[0], z+d[1]
				if nx < 0 || nz < 0 || nx >= w || nz >= h {
					continue
				}
				n := nz*w + nx
				if !seen[n] && s.MetalMap[n] > 0 {
					seen[n] = true
					stack = append(stack, n)
				}
			}
		}
		if sum > 0 {
			out = append(out, spot{sx / sum, sz / sum, sum})
		}
	}
	// very large regions (metal maps painted everywhere) are not spots
	if len(out) > 2000 {
		return nil
	}
	return out
}

func (e *Exporter) addFeatures(b *unitexport.Build, mapColl string) {
	m := e.M
	resolve := func(obj string) string {
		if p, ok := m.FS.FindFirst("objects3d/"+obj, obj, "objects3d/"+obj+".s3o"); ok {
			return p
		}
		return ""
	}
	defs := LoadFeatureDefs(m.FS, resolve)
	if e.G != nil {
		for _, u := range e.G.Units {
			for _, w := range u.Wrecks {
				if _, ok := defs[w.Name]; !ok {
					defs[w.Name] = &FeatureDef{Name: w.Name, Object: w.Object}
				}
			}
		}
	}
	byName := map[string][]Placement{}
	for _, f := range m.Features {
		byName[f.Name] = append(byName[f.Name], f)
	}
	names := make([]string, 0, len(byName))
	for n := range byName {
		names = append(names, n)
	}
	sort.Strings(names)
	fc := "features"
	b.Collection(fc, mapColl)
	lib := "feature library"
	b.Collection(lib, "")
	for i := range b.M.Collections {
		if b.M.Collections[i].Name == lib {
			b.M.Collections[i].Hidden = true
		}
	}
	missing := map[string]int{}
	placed := 0
	for _, n := range names {
		list := byName[n]
		var model, normal string
		isUnit := list[0].IsUnit
		if isUnit && e.G != nil {
			if u, ok := e.G.Units[n]; ok {
				model, normal = u.Object, u.NormalTex
			}
		} else if d, ok := defs[n]; ok {
			model, normal = d.Object, d.NormalTex
		}
		if model == "" && strings.Contains(n, "geovent") {
			gc := "geothermal vents"
			b.Collection(gc, mapColl)
			for i, p := range list {
				b.M.Objects = append(b.M.Objects, &scene.Object{
					Name: fmt.Sprintf("geovent_%02d", i), Kind: "empty", Collection: gc, EmptyType: "SPHERE",
					EmptySize: 16 * e.Opt.Scale, Location: e.toBlender(p.X, p.Y, p.Z), Scale: scene.One3(),
					Props: map[string]any{"elmo_x": p.X, "elmo_z": p.Z},
				})
			}
			continue
		}
		if model == "" {
			missing[n] += len(list)
			continue
		}
		src := "feat_" + n
		b.Collection(src, lib)
		mdl, err := e.UX.LoadModel(n, model)
		if err != nil {
			missing[n] += len(list)
			continue
		}
		mat, err := e.UX.MaterialFor(b, mdl, normal, n)
		if err != nil {
			missing[n] += len(list)
			continue
		}
		b.M.Objects = append(b.M.Objects, &scene.Object{
			Name: n, Kind: "mesh", Collection: src, Scale: scene.One3(),
			Mesh: unitexport.MeshFromModel(b, mdl, n, mat),
		})
		inst := make([]float32, 0, len(list)*5)
		for _, p := range list {
			loc := e.toBlender(p.X, p.Y, p.Z)
			inst = append(inst, float32(loc[0]), float32(loc[1]), float32(loc[2]), float32(p.Heading), float32(p.Scale))
		}
		ref := b.Blob.F32(inst)
		b.M.Objects = append(b.M.Objects, &scene.Object{
			Name: "features_" + n, Kind: "instances", Collection: fc, Instance: src, Instances: &ref, Scale: scene.One3(),
		})
		placed += len(list)
	}
	if len(missing) > 0 {
		var parts []string
		for n, c := range missing {
			parts = append(parts, fmt.Sprintf("%s(%d)", n, c))
		}
		sort.Strings(parts)
		log.Printf("warning: %d feature types without a model (missing content? try --content): %s", len(missing), strings.Join(parts, " "))
	}
	if e.Opt.Verbose {
		log.Printf("placed %d features of %d types", placed, len(names)-len(missing))
	}
}

func (e *Exporter) environment(b *unitexport.Build) {
	info := e.M.Info
	atm := info.Sub("atmosphere")
	lt := info.Sub("lighting")
	sky := vec3(atm.Sub("skycolor"), [3]float64{0.1, 0.15, 0.7})
	sun := vec3(atm.Sub("suncolor"), [3]float64{1, 1, 1})
	if l := vec3(lt.Sub("grounddiffusecolor"), [3]float64{-1, 0, 0}); l[0] >= 0 {
		sun = l
	}
	dir := vec3(lt.Sub("sundir"), [3]float64{0, 1, 2})
	// engine: direction towards the sun (x, y, z) -> Blender (x, -z, y)
	bx, by, bz := dir[0], -dir[2], dir[1]
	l := math.Sqrt(bx*bx + by*by + bz*bz)
	if l > 0 {
		bx, by, bz = bx/l, by/l, bz/l
	}
	// sun lamp points along its local -Z: rotate -Z onto -dir
	elev := math.Asin(bz)
	azim := math.Atan2(by, bx)
	rot := [3]float64{math.Pi/2 - elev, 0, azim + math.Pi/2}
	b.M.Objects = append(b.M.Objects, &scene.Object{
		Name: "Sun", Kind: "light", Collection: "map " + e.M.Name, LightType: "SUN",
		LightColor: sun, LightEnergy: 4, Rotation: rot, Scale: scene.One3(),
	})
	b.M.Settings.CameraTarget = [3]float64{0, 0, 0}
	W := float64(e.M.SMF.MapX*e.M.SMF.SquareSize) * e.Opt.Scale
	H := float64(e.M.SMF.MapY*e.M.SMF.SquareSize) * e.Opt.Scale
	b.M.Settings.CameraRadius = math.Max(W, H) / 2 / 5.5 * 2.2
	b.M.Settings.WorldColor = &sky
	if sb := atm.Str("skybox"); sb != "" {
		if p, ok := e.M.FS.FindFirst("maps/"+sb, sb); ok {
			if data, err := e.M.FS.Read(p); err == nil {
				if faces, err := img.DecodeDDSCube(data); err == nil {
					pano := img.CubeToEquirect(faces, 2048, 1024)
					fn := filepath.Join(e.TexDir, "skybox_equirect.png")
					if img.SavePNG(fn, pano) == nil {
						b.M.Settings.WorldTexture = fn
					}
				} else if e.Opt.Verbose {
					log.Printf("skybox %s: %v", sb, err)
				}
			}
		}
	}
	b.M.Settings.WorldStrength = 0.8
	b.M.Settings.ClipEnd = math.Max(W, H) * 4
}

// skirt builds vertical walls around the terrain border so the map reads
// as a solid block. Walls reuse the border texels of the terrain texture.
func (e *Exporter) skirt(b *unitexport.Build, heights []float32, gw, gh, step, mat int, coll string) *scene.Object {
	s := e.M.SMF
	sc := e.Opt.Scale
	sp := float64(s.SquareSize*step) * sc
	base := float32((math.Min(s.MinH, 0) - 0.08*(s.MaxH-s.MinH) - 20) * sc)
	// border loop (clockwise in grid coords): top row, right column, bottom row, left column
	type pt struct{ x, z int }
	var loop []pt
	for x := 0; x < gw; x++ {
		loop = append(loop, pt{x, 0})
	}
	for z := 1; z < gh; z++ {
		loop = append(loop, pt{gw - 1, z})
	}
	for x := gw - 2; x >= 0; x-- {
		loop = append(loop, pt{x, gh - 1})
	}
	for z := gh - 2; z > 0; z-- {
		loop = append(loop, pt{0, z})
	}
	tl := e.toBlender(0, 0, 0)
	var pos, uv []float32
	var tris []uint32
	n := len(loop)
	for _, p := range loop {
		x := float32(tl[0] + float64(p.x)*sp)
		y := float32(tl[1] - float64(p.z)*sp)
		pos = append(pos, x, y, heights[p.z*gw+p.x], x, y, base)
	}
	uvOf := func(p pt) (float32, float32) {
		return float32(p.x) / float32(gw-1), 1 - float32(p.z)/float32(gh-1)
	}
	for i := 0; i < n; i++ {
		j := (i + 1) % n
		a, ab, c, cb := uint32(2*i), uint32(2*i+1), uint32(2*j), uint32(2*j+1)
		// outward facing (loop runs clockwise seen from above)
		tris = append(tris, a, ab, cb, a, cb, c)
		ua, va := uvOf(loop[i])
		uc, vc := uvOf(loop[j])
		uv = append(uv, ua, va, ua, va, uc, vc, ua, va, uc, vc, uc, vc)
	}
	ms := &scene.Mesh{Name: "terrain_skirt_" + e.M.Name, Positions: b.Blob.F32(pos), Triangles: b.Blob.U32(tris), Materials: []int{mat}}
	cu := b.Blob.F32(uv)
	ms.CornerUV = &cu
	return &scene.Object{Name: "terrain_skirt", Kind: "mesh", Collection: coll, Mesh: ms, Scale: scene.One3()}
}
