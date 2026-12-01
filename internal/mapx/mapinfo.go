package mapx

import (
	"fmt"
	"log"
	"math"
	"path"
	"sort"
	"strconv"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/luax"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

// Map bundles everything needed to export a map.
type Map struct {
	FS       *vfs.FS
	Name     string // archive / smf base name
	SMFPath  string
	SMF      *SMF
	Info     luax.Table // mapinfo (lua) or converted SMD
	Features []Placement
	Starts   [][2]float64
	Dropped  int // placements outside the map
}

// Placement of a feature or (static) unit on the map.
type Placement struct {
	Name    string
	X, Z    float64
	Y       float64 // ground height filled in by Load
	Heading float64 // radians
	Scale   float64
	IsUnit  bool
}

// Load reads the map found in fs (the map archive must be mounted first).
func Load(fs *vfs.FS, name string) (*Map, error) {
	smfs := fs.List("maps", ".smf")
	if len(smfs) == 0 {
		return nil, fmt.Errorf("no .smf found in map archive")
	}
	m := &Map{FS: fs, Name: name, SMFPath: smfs[0]}
	data, err := fs.Read(m.SMFPath)
	if err != nil {
		return nil, err
	}
	if m.SMF, err = ParseSMF(data); err != nil {
		return nil, fmt.Errorf("%s: %w", m.SMFPath, err)
	}
	m.loadInfo()
	if smf := m.Info.Sub("smf"); len(smf) > 0 {
		if v, ok := smf["minheight"]; ok {
			m.SMF.MinH = toF(v, m.SMF.MinH)
		}
		if v, ok := smf["maxheight"]; ok {
			m.SMF.MaxH = toF(v, m.SMF.MaxH)
		}
	}
	m.loadStarts()
	m.loadFeatures()
	return m, nil
}

func toF(v any, def float64) float64 {
	switch x := v.(type) {
	case float64:
		return x
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	}
	return def
}

func (m *Map) loadInfo() {
	if m.FS.Exists("mapinfo.lua") {
		v, err := luax.EvalFile(m.FS, "mapinfo.lua")
		if err == nil {
			if t, ok := v.(luax.Table); ok {
				m.Info = t
				return
			}
		} else {
			log.Printf("warning: mapinfo.lua: %v", err)
		}
	}
	m.Info = luax.Table{}
	smds := m.FS.List("maps", ".smd")
	if len(smds) == 0 {
		return
	}
	data, err := m.FS.Read(smds[0])
	if err != nil {
		return
	}
	t := luax.ParseTDF(string(data))
	mp := t.Sub("map")
	// normalize SMD into mapinfo-like keys
	info := luax.Table{}
	info["name"] = mp.Str("description")
	smf := luax.Table{}
	if v := mp.Str("minheight"); v != "" {
		smf["minheight"] = v
	}
	if v := mp.Str("maxheight"); v != "" {
		smf["maxheight"] = v
	}
	if s := mp.Sub("smf"); len(s) > 0 {
		for k, v := range s {
			smf[k] = v
		}
	}
	info["smf"] = smf
	res := luax.Table{}
	if v := mp.Str("detailtex"); v != "" {
		res["detailtex"] = v
	}
	info["resources"] = res
	teams := luax.Table{}
	for k, v := range mp {
		if strings.HasPrefix(k, "team") {
			tt, ok := v.(luax.Table)
			if !ok {
				continue
			}
			idx := strings.TrimPrefix(k, "team")
			teams[idx] = luax.Table{"startpos": luax.Table{"x": tt.Str("startposx"), "z": tt.Str("startposz")}}
		}
	}
	info["teams"] = teams
	if w := mp.Sub("water"); len(w) > 0 {
		info["water"] = w
	}
	if a := mp.Sub("atmosphere"); len(a) > 0 {
		info["atmosphere"] = a
	}
	if l := mp.Sub("lighting"); len(l) > 0 {
		info["lighting"] = l
	}
	m.Info = info
}

func (m *Map) loadStarts() {
	teams := m.Info.Sub("teams")
	keys := teams.Keys()
	sort.Slice(keys, func(i, j int) bool {
		a, _ := strconv.Atoi(keys[i])
		b, _ := strconv.Atoi(keys[j])
		return a < b
	})
	for _, k := range keys {
		sp := teams.Sub(k).Sub("startpos")
		x, z := sp.Num("x", math.NaN()), sp.Num("z", math.NaN())
		if math.IsNaN(x) || math.IsNaN(z) {
			continue
		}
		m.Starts = append(m.Starts, [2]float64{x, z})
	}
}

func headingToRad(h float64) float64 { return h * 2 * math.Pi / 65536.0 }

func (m *Map) loadFeatures() {
	s := m.SMF
	for _, f := range s.Features {
		if f.Type < 0 || f.Type >= len(s.FeatureTypes) {
			continue
		}
		sc := f.Size
		if sc <= 0 {
			sc = 1
		}
		m.Features = append(m.Features, Placement{
			Name: strings.ToLower(s.FeatureTypes[f.Type]), X: f.X, Z: f.Z, Heading: headingToRad(f.Rotation), Scale: 1,
		})
	}
	// BAR / smoth FeaturePlacer config
	for _, p := range []string{"mapconfig/featureplacer/set.lua", "mapconfig/featureplacer/config.lua"} {
		if !m.FS.Exists(p) {
			continue
		}
		v, err := luax.EvalFile(m.FS, p)
		if err != nil {
			log.Printf("warning: %s: %v", p, err)
			continue
		}
		t, ok := v.(luax.Table)
		if !ok {
			continue
		}
		add := func(list luax.Table, unit bool) {
			for _, e := range list.Array() {
				et, ok := e.(luax.Table)
				if !ok {
					continue
				}
				name := strings.ToLower(et.Str("name"))
				if name == "" {
					continue
				}
				sc := et.Num("scale", 1)
				if sc <= 0 {
					sc = 1
				}
				m.Features = append(m.Features, Placement{
					Name: name, X: et.Num("x", 0), Z: et.Num("z", 0), Heading: headingToRad(et.Num("rot", 0)),
					Scale: sc, IsUnit: unit,
				})
			}
		}
		add(t.Sub("objectlist"), false)
		add(t.Sub("unitlist"), true)
		add(t.Sub("buildinglist"), true)
		break
	}
	// the engine refuses to create features outside the map
	W := float64(s.MapX * s.SquareSize)
	H := float64(s.MapY * s.SquareSize)
	kept := m.Features[:0]
	for _, f := range m.Features {
		if f.X < 0 || f.Z < 0 || f.X > W || f.Z > H {
			m.Dropped++
			continue
		}
		f.Y = s.HeightAt(f.X, f.Z)
		kept = append(kept, f)
	}
	m.Features = kept
}

// Resource returns the vfs path of a mapinfo resource texture.
func (m *Map) Resource(key string) string {
	v := m.Info.Sub("resources").Str(strings.ToLower(key))
	if v == "" {
		return ""
	}
	if p, ok := m.FS.FindFirst("maps/"+v, v, "bitmaps/"+v); ok {
		return p
	}
	return ""
}

// SMTFiles reads the tile files referenced by the SMF.
func (m *Map) SMTFiles() ([][]byte, error) {
	var out [][]byte
	for _, f := range m.SMF.TileFiles {
		p, ok := m.FS.FindFirst("maps/"+f, f, "maps/"+path.Base(f))
		if !ok {
			return nil, fmt.Errorf("tile file %s not found", f)
		}
		d, err := m.FS.Read(p)
		if err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, nil
}

// ---------------------------------------------------------------- feature defs

type FeatureDef struct {
	Name      string
	Object    string // normalized model path
	NormalTex string
	Floating  bool
}

// LoadFeatureDefs collects feature definitions from features/*.lua and
// features/*.tdf in all mounted content, plus unit corpses.
func LoadFeatureDefs(fs *vfs.FS, resolveModel func(string) string) map[string]*FeatureDef {
	defs := map[string]*FeatureDef{}
	addDef := func(name string, t luax.Table) {
		name = strings.ToLower(name)
		obj := t.Str("object")
		if obj == "" {
			return
		}
		d := &FeatureDef{Name: name, Object: resolveModel(obj), Floating: t.Bool("floating")}
		cp := t.Sub("customparams")
		d.NormalTex = cp.Str("normaltex")
		if d.Object == "" {
			return
		}
		if _, exists := defs[name]; !exists {
			defs[name] = d
		}
	}
	for _, f := range fs.List("features", "") {
		switch {
		case strings.HasSuffix(f, ".lua"):
			v, err := luax.EvalFile(fs, f)
			if err != nil {
				continue
			}
			t, ok := v.(luax.Table)
			if !ok {
				continue
			}
			// either {name = def, ...} or a single def with .name
			if t.Str("object") != "" {
				addDef(t.Str("name"), t)
				continue
			}
			for k, v := range t {
				if dt, ok := v.(luax.Table); ok {
					addDef(k, dt)
				}
			}
		case strings.HasSuffix(f, ".tdf"):
			data, err := fs.Read(f)
			if err != nil {
				continue
			}
			t := luax.ParseTDF(string(data))
			for k, v := range t {
				if dt, ok := v.(luax.Table); ok {
					addDef(k, dt)
				}
			}
		}
	}
	return defs
}
