package unitexport

import (
	"fmt"
	"image"
	"log"
	"math"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gethiox/BAR-Extractor/internal/atlas"
	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/img"
	"github.com/gethiox/BAR-Extractor/internal/s3o"
	"github.com/gethiox/BAR-Extractor/internal/scene"
	"github.com/gethiox/BAR-Extractor/internal/textures"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

type Options struct {
	Scale       float64
	Compact     bool
	Padding     int
	PowerOfTwo  bool
	Animations  bool
	Wrecks      bool
	TeamColor   [3]float64
	AimHeading  float64 // degrees
	AimPitch    float64 // degrees
	AnimSeconds float64
	Verbose     bool
	// CompactMaxFraction: in compact mode, models whose packed texture
	// would exceed this fraction of the atlas area keep the shared atlas.
	CompactMaxFraction float64
}

func DefaultOptions() Options {
	return Options{
		Scale:       0.1,
		Compact:     false,
		Padding:     4,
		Animations:  true,
		Wrecks:      true,
		TeamColor:   [3]float64{0.0, 0.33, 1.0},
		AimHeading:  45,
		AimPitch:    10,
		AnimSeconds: 6,

		CompactMaxFraction: 0.6,
	}
}

// AnimBaker produces actions for a unit (implemented by the anim
// package; kept as an interface to avoid an import cycle).
type AnimBaker interface {
	Bake(u *game.UnitDef, m *Model) (*AnimResult, error)
}

// AnimResult holds baked actions plus pieces that need visibility bones.
type AnimResult struct {
	Actions      []scene.Action
	HiddenAtRest map[int]bool // pieces hidden after Create()
	VisPieces    map[int]bool // pieces whose visibility is animated
}

type Exporter struct {
	G     *game.Game
	Tex   *textures.Cache
	Opt   Options
	Baker AnimBaker

	alphaMu sync.Mutex
	alpha   map[string]bool
}

func New(g *game.Game, tex *textures.Cache, opt Options) *Exporter {
	return &Exporter{G: g, Tex: tex, Opt: opt, alpha: map[string]bool{}}
}

// Build accumulates one output .blend file.
type Build struct {
	M      *scene.Manifest
	Blob   *scene.Blob
	TexDir string // directory for per-file (compact) textures
	// TempFiles are written for Blender to pack and can be deleted after
	// the .blend was built (compact textures when packing is enabled).
	TempFiles []string
	// TempTextures: per-file textures are only needed until packed.
	TempTextures bool
	images       map[string]int
	mats         map[string]int
	colls        map[string]bool
}

func NewBuild(blendPath, texDir string) (*Build, error) {
	blob, err := scene.NewBlob(strings.TrimSuffix(blendPath, ".blend") + ".barex.bin")
	if err != nil {
		return nil, err
	}
	b := &Build{
		M: &scene.Manifest{
			Version:  1,
			Output:   blendPath,
			BlobPath: strings.TrimSuffix(blendPath, ".blend") + ".barex.bin",
		},
		Blob:   blob,
		TexDir: texDir,
		images: map[string]int{},
		mats:   map[string]int{},
		colls:  map[string]bool{},
	}
	return b, nil
}

func (b *Build) Collection(name, parent string) {
	if b.colls[name] {
		return
	}
	b.colls[name] = true
	b.M.Collections = append(b.M.Collections, scene.Collection{Name: name, Parent: parent})
}

func (b *Build) SetCollectionOffset(name string, off [3]float64) {
	for i := range b.M.Collections {
		if b.M.Collections[i].Name == name {
			b.M.Collections[i].Offset = off
		}
	}
}

func (b *Build) Image(name, file, colorspace string) int {
	key := file
	if i, ok := b.images[key]; ok {
		return i
	}
	// shared (atlas) textures are referenced, per-file textures packed
	pack := strings.HasPrefix(file, b.TexDir+string(filepath.Separator))
	b.M.Images = append(b.M.Images, scene.Image{Name: name, Path: file, ColorSpace: colorspace, AlphaMode: "CHANNEL_PACKED", Pack: pack})
	i := len(b.M.Images) - 1
	b.images[key] = i
	return i
}

func (b *Build) Material(m scene.Material) int {
	if i, ok := b.mats[m.Name]; ok {
		return i
	}
	b.M.Materials = append(b.M.Materials, m)
	i := len(b.M.Materials) - 1
	b.mats[m.Name] = i
	return i
}

func (b *Build) HasMaterial(name string) (int, bool) {
	i, ok := b.mats[name]
	return i, ok
}

// ---------------------------------------------------------------- textures

// NormalFor picks the normal map following BAR's material rules.
func (e *Exporter) NormalFor(tex1, unitNormal string) string {
	if unitNormal != "" {
		if p, ok := e.G.FS.FindFirst(unitNormal, "unittextures/"+path.Base(unitNormal)); ok {
			if !strings.Contains(p, "blank_normal") {
				return p
			}
			return ""
		}
	}
	l := strings.ToLower(tex1)
	var c []string
	switch {
	case strings.Contains(l, "arm_wreck"):
		c = append(c, "unittextures/Arm_wreck_color_normal.dds")
	case strings.Contains(l, "arm_color"):
		c = append(c, "unittextures/Arm_normal.dds")
	case strings.Contains(l, "cor_color_wreck"):
		c = append(c, "unittextures/cor_color_wreck_normal.dds")
	case strings.Contains(l, "cor_color"):
		c = append(c, "unittextures/cor_normal.dds")
	case strings.Contains(l, "leg_wreck"):
		c = append(c, "unittextures/leg_wreck_normal.dds")
	case strings.Contains(l, "leg_color"):
		c = append(c, "unittextures/leg_normal.dds")
	}
	base := strings.TrimSuffix(path.Base(l), path.Ext(l))
	for _, rep := range []string{strings.Replace(base, "_color", "_normal", 1), base + "_normal", strings.Replace(base, "color", "normal", 1)} {
		if rep != base {
			for _, ext := range []string{".dds", ".tga", ".png"} {
				c = append(c, "unittextures/"+rep+ext)
			}
		}
	}
	if p, ok := e.G.FS.FindFirst(c...); ok {
		return p
	}
	return ""
}

func (e *Exporter) hasAlpha(key string, im *image.NRGBA) bool {
	e.alphaMu.Lock()
	defer e.alphaMu.Unlock()
	if v, ok := e.alpha[key]; ok {
		return v
	}
	v := false
	for i := 3; i < len(im.Pix); i += 4 {
		if im.Pix[i] < 128 {
			v = true
			break
		}
	}
	e.alpha[key] = v
	return v
}

// texSet resolves the three textures of a model.
type texSet struct{ color, other, normal string }

func (e *Exporter) resolveTextures(m *Model, unitNormal string) texSet {
	ts := texSet{color: e.G.ResolveTexture(m.Tex1), other: e.G.ResolveTexture(m.Tex2)}
	ts.normal = e.NormalFor(m.Tex1, unitNormal)
	return ts
}

func matBaseName(ts texSet) string {
	b := strings.TrimSuffix(path.Base(ts.color), path.Ext(ts.color))
	if b == "" {
		return "untextured"
	}
	return b
}

// MaterialFor creates (or reuses) a material for a model and returns its
// index. In compact mode the model's UVs are rewritten.
func (e *Exporter) MaterialFor(b *Build, m *Model, unitNormal string, ownerName string) (int, error) {
	return e.materialFor(b, m, unitNormal, ownerName, e.Opt.Compact)
}

func (e *Exporter) materialFor(b *Build, m *Model, unitNormal string, ownerName string, compact bool) (int, error) {
	ts := e.resolveTextures(m, unitNormal)
	params := map[string]float64{"ao_strength": 1.0}
	if ts.color == "" {
		mi := b.Material(scene.Material{Name: "BAR_untextured", Kind: "unit", Color: -1, Other: -1, Normal: -1, Params: params})
		return mi, nil
	}
	if !compact {
		name := "BAR_" + matBaseName(ts)
		if i, ok := b.HasMaterial(name); ok {
			return i, nil
		}
		mat := scene.Material{Name: name, Kind: "unit", Color: -1, Other: -1, Normal: -1, Params: params}
		if p, err := e.Tex.Export(ts.color); err == nil {
			mat.Color = b.Image(textures.PNGName(ts.color), p, "Non-Color")
		} else {
			log.Printf("warning: %s: %v", ts.color, err)
		}
		if ts.other != "" {
			if p, err := e.Tex.Export(ts.other); err == nil {
				mat.Other = b.Image(textures.PNGName(ts.other), p, "Non-Color")
				if im, err := e.Tex.Get(ts.other); err == nil {
					mat.UseAlpha = e.hasAlpha(ts.other, im)
				}
			}
		}
		if ts.normal != "" {
			if p, err := e.Tex.Export(ts.normal); err == nil {
				mat.Normal = b.Image(textures.PNGName(ts.normal), p, "Non-Color")
			}
		}
		return b.Material(mat), nil
	}

	// ---- compact mode: per-model textures
	cim, err := e.Tex.Get(ts.color)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", ts.color, err)
	}
	lay := atlas.Compute(m.CornerUV, m.Tris, cim.Bounds().Dx(), cim.Bounds().Dy(), atlas.Options{
		Padding: e.Opt.Padding, PowerOfTwo: e.Opt.PowerOfTwo, Multiple: 4, MergeSlack: e.Opt.Padding,
	})
	if lay == nil || lay.UsedFraction() > e.Opt.CompactMaxFraction {
		// no real saving: keep using the shared atlas for this model
		if e.Opt.Verbose {
			f := 1.0
			if lay != nil {
				f = lay.UsedFraction()
			}
			log.Printf("%s: compact texture would use %.0f%% of the atlas, using the shared atlas", ownerName, 100*f)
		}
		return e.materialFor(b, m, unitNormal, ownerName, false)
	}
	m.CornerUV = lay.RemapUV(m.CornerUV)
	if e.Opt.Verbose {
		log.Printf("%s: compact texture %dx%d (%.1f%% of atlas, %d islands)", ownerName, lay.W, lay.H, 100*lay.UsedFraction(), len(lay.Places))
	}
	mat := scene.Material{Name: ownerName, Kind: "unit", Color: -1, Other: -1, Normal: -1, Params: params}
	write := func(src, suffix string) (int, *image.NRGBA, error) {
		im, err := e.Tex.Get(src)
		if err != nil {
			return -1, nil, err
		}
		out := lay.Apply(im)
		if suffix == "normal" {
			// normal map alpha (height) is unused by the Blender shader:
			// saving opaque lets the PNG encoder drop the channel
			for i := 3; i < len(out.Pix); i += 4 {
				out.Pix[i] = 255
			}
		}
		fn := filepath.Join(b.TexDir, ownerName+"_"+suffix+".png")
		if err := img.SavePNG(fn, out); err != nil {
			return -1, nil, err
		}
		if b.TempTextures {
			b.TempFiles = append(b.TempFiles, fn)
		}
		return b.Image(ownerName+"_"+suffix+".png", fn, "Non-Color"), out, nil
	}
	if mat.Color, _, err = write(ts.color, "color"); err != nil {
		return 0, err
	}
	if ts.other != "" {
		idx, oim, err := write(ts.other, "other")
		if err == nil {
			mat.Other = idx
			mat.UseAlpha = e.hasAlpha(ownerName+"_other", oim)
		} else {
			log.Printf("warning: %s: %v", ts.other, err)
		}
	}
	if ts.normal != "" {
		if idx, _, err := write(ts.normal, "normal"); err == nil {
			mat.Normal = idx
		} else {
			log.Printf("warning: %s: %v", ts.normal, err)
		}
	}
	return b.Material(mat), nil
}

// ---------------------------------------------------------------- loading

func (e *Exporter) LoadModel(name, p string) (*Model, error) {
	if !strings.HasSuffix(strings.ToLower(p), ".s3o") {
		return nil, fmt.Errorf("unsupported model format: %s", p)
	}
	data, err := e.G.FS.Read(p)
	if err != nil {
		return nil, err
	}
	sm, err := s3o.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", p, err)
	}
	return FromS3O(name, sm, e.Opt.Scale)
}

// ---------------------------------------------------------------- objects

func meshFromModel(b *Build, m *Model, name string, mat int, groups bool, visBone map[int]bool) *scene.Mesh {
	ms := &scene.Mesh{
		Name:      name,
		Positions: b.Blob.F32(m.Positions),
		Triangles: b.Blob.U32(m.Tris),
		Materials: []int{mat},
		Smooth:    true,
	}
	cn := b.Blob.F32(m.CornerN)
	ms.CornerNormals = &cn
	cu := b.Blob.F32(m.CornerUV)
	ms.CornerUV = &cu
	ca := b.Blob.F32(m.CornerAO)
	ms.CornerAO = &ca
	if groups {
		per := make([][]uint32, len(m.Pieces))
		for v, p := range m.VertPiece {
			per[p] = append(per[p], uint32(v))
		}
		for i, idx := range per {
			if len(idx) == 0 {
				continue
			}
			gname := m.Pieces[i].Name
			if visBone[i] {
				gname = visBoneName(gname)
			}
			ms.VertexGroups = append(ms.VertexGroups, scene.VertexGroup{Name: gname, Indices: b.Blob.U32(idx)})
		}
	}
	return ms
}

func visBoneName(piece string) string { return piece + ".vis" }

// MeshFromModel builds a static mesh (no vertex groups).
func MeshFromModel(b *Build, m *Model, name string, mat int) *scene.Mesh {
	return meshFromModel(b, m, name, mat, false, nil)
}

// boneLength picks a display length relative to model size.
func boneLength(m *Model) float64 {
	s := math.Max(m.MaxB[0]-m.MinB[0], math.Max(m.MaxB[1]-m.MinB[1], m.MaxB[2]-m.MinB[2]))
	return math.Max(s*0.06, 0.02*m.Scale*10)
}

// AddUnit adds an armature + skinned mesh for a unit. loc is the
// placement offset in Blender space.
func (e *Exporter) AddUnit(b *Build, u *game.UnitDef, coll string, loc [3]float64) (*Model, error) {
	if u.Object == "" {
		return nil, fmt.Errorf("unit %s has no model", u.Name)
	}
	m, err := e.LoadModel(u.Name, u.Object)
	if err != nil {
		return nil, err
	}
	var anim *AnimResult
	if e.Opt.Animations && e.Baker != nil {
		anim, err = e.Baker.Bake(u, m)
		if err != nil {
			log.Printf("warning: %s: animation: %v", u.Name, err)
			anim = nil
		}
	}
	mat, err := e.MaterialFor(b, m, u.NormalTex, u.Name)
	if err != nil {
		return nil, err
	}
	var hiddenRest map[int]bool
	if anim != nil {
		hiddenRest = anim.HiddenAtRest
	}
	m.ComputeVisibleBounds(hiddenRest)
	vis := map[int]bool{}
	if anim != nil {
		for k := range anim.VisPieces {
			vis[k] = true
		}
		for k := range anim.HiddenAtRest {
			vis[k] = true
		}
	}
	armName := u.Name
	arm := &scene.Armature{Name: armName + "_rig"}
	L := boneLength(m)
	for i, p := range m.Pieces {
		g := ToBlender(p.Global)
		h := [3]float64{g[0] * e.Opt.Scale, g[1] * e.Opt.Scale, g[2] * e.Opt.Scale}
		arm.Bones = append(arm.Bones, scene.Bone{
			Name: p.Name, Parent: p.Parent, Head: h,
			Tail:   [3]float64{h[0], h[1] + L, h[2]},
			Deform: !vis[i],
		})
	}
	for i, p := range m.Pieces {
		if !vis[i] {
			continue
		}
		h := arm.Bones[i].Head
		arm.Bones = append(arm.Bones, scene.Bone{
			Name: visBoneName(p.Name), Parent: i, Head: h,
			Tail:   [3]float64{h[0], h[1] + L*0.5, h[2]},
			Deform: true,
		})
	}
	props := map[string]any{
		"bar_unit":        u.Name,
		"bar_name":        u.HumanName,
		"bar_description": u.Description,
		"bar_faction":     u.Faction,
		"bar_model":       u.Object,
		"bar_script":      u.Script,
	}
	ao := &scene.Object{
		Name: armName, Kind: "armature", Collection: coll, Armature: arm,
		Location: loc, Scale: scene.One3(), Props: props,
	}
	if anim != nil {
		for _, a := range anim.Actions {
			a2 := a
			a2.Curves = make([]scene.Curve, len(a.Curves))
			for i, c := range a.Curves {
				c.Keys = b.Blob.F32(c.KeysRaw)
				c.KeysRaw = nil
				a2.Curves[i] = c
			}
			ao.Actions = append(ao.Actions, a2)
		}
	}
	b.M.Objects = append(b.M.Objects, ao)
	mo := &scene.Object{
		Name: u.Name + "_mesh", Kind: "mesh", Collection: coll, Parent: armName,
		ArmatureObject: armName, Mesh: meshFromModel(b, m, u.Name, mat, true, vis),
		Scale: scene.One3(),
	}
	b.M.Objects = append(b.M.Objects, mo)
	return m, nil
}

// AddStatic adds a plain mesh object (wrecks, map features).
func (e *Exporter) AddStatic(b *Build, name, modelPath, coll string, loc [3]float64, props map[string]any) (*Model, error) {
	m, err := e.LoadModel(name, modelPath)
	if err != nil {
		return nil, err
	}
	mat, err := e.MaterialFor(b, m, "", name)
	if err != nil {
		return nil, err
	}
	mo := &scene.Object{
		Name: name, Kind: "mesh", Collection: coll,
		Mesh: meshFromModel(b, m, name, mat, false, nil), Location: loc, Scale: scene.One3(),
		Props: props,
	}
	b.M.Objects = append(b.M.Objects, mo)
	return m, nil
}

var _ = vfs.Normalize
