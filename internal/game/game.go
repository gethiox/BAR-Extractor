// Package game loads BAR game content: unit definitions, model and
// texture references, and human readable names.
package game

import (
	"encoding/json"
	"fmt"
	"log"
	"path"
	"sort"
	"strings"
	"sync"

	"github.com/gethiox/BAR-Extractor/internal/luax"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

type Wreck struct {
	Key    string // "dead", "heap"
	Name   string // feature name: <unit>_dead
	Object string // normalized model path
}

type Weapon struct {
	Def        string
	OnlyTarget string
}

type UnitDef struct {
	Name        string
	Faction     string // arm, cor, leg, raptor, scav, other
	HumanName   string
	Description string
	Object      string // normalized vfs path of the model
	Script      string // normalized vfs path of the script
	NormalTex   string
	Subfolder   string
	Speed       float64 // elmos per second
	TurnRate    float64
	CanFly      bool
	IsBuilder   bool
	IsFactory   bool
	IsTank      bool
	IsShip      bool
	IsBuilding  bool
	NumWeapons  int
	Activate    bool // activatewhenbuilt
	Wrecks      []Wreck
	Raw         luax.Table
}

type Game struct {
	FS    *vfs.FS
	Units map[string]*UnitDef
	names map[string]string
	descs map[string]string
	mu    sync.Mutex
}

func Load(fs *vfs.FS) (*Game, error) {
	g := &Game{FS: fs, Units: map[string]*UnitDef{}, names: map[string]string{}, descs: map[string]string{}}
	g.loadNames()
	files := fs.List("units", ".lua")
	if len(files) == 0 {
		return nil, fmt.Errorf("no unit definitions found (is this a BAR game directory?)")
	}
	for _, f := range files {
		v, err := luax.EvalFile(fs, f)
		if err != nil {
			log.Printf("warning: unitdef %s: %v", f, err)
			continue
		}
		t, ok := v.(luax.Table)
		if !ok {
			continue
		}
		for name, ud := range t {
			udt, ok := ud.(luax.Table)
			if !ok {
				continue
			}
			u := g.makeUnit(name, udt)
			if u != nil {
				g.Units[name] = u
			}
		}
	}
	return g, nil
}

func (g *Game) loadNames() {
	data, err := g.FS.Read("language/en/units.json")
	if err != nil {
		return
	}
	var j struct {
		Units struct {
			Names        map[string]string `json:"names"`
			Descriptions map[string]string `json:"descriptions"`
		} `json:"units"`
	}
	if json.Unmarshal(data, &j) == nil {
		for k, v := range j.Units.Names {
			g.names[strings.ToLower(k)] = v
		}
		for k, v := range j.Units.Descriptions {
			g.descs[strings.ToLower(k)] = v
		}
	}
}

func factionOf(name string) string {
	switch {
	case strings.HasSuffix(name, "_scav"):
		return "scav"
	case strings.HasPrefix(name, "arm"):
		return "arm"
	case strings.HasPrefix(name, "cor"):
		return "cor"
	case strings.HasPrefix(name, "leg"):
		return "leg"
	case strings.HasPrefix(name, "raptor") || strings.Contains(name, "chicken"):
		return "raptor"
	}
	return "other"
}

// ResolveModel turns a unitdef objectname into a vfs path.
func (g *Game) ResolveModel(obj string) string {
	if obj == "" {
		return ""
	}
	c := []string{"objects3d/" + obj, obj}
	if path.Ext(obj) == "" {
		c = append(c, "objects3d/"+obj+".s3o", "objects3d/"+obj+".3do", obj+".s3o")
	}
	if p, ok := g.FS.FindFirst(c...); ok {
		return p
	}
	return ""
}

func (g *Game) ResolveScript(s string) string {
	if s == "" {
		return ""
	}
	if p, ok := g.FS.FindFirst("scripts/"+s, s); ok {
		return p
	}
	return ""
}

// ResolveTexture finds a model texture (s3o texture names are relative
// to unittextures/).
func (g *Game) ResolveTexture(t string) string {
	if t == "" {
		return ""
	}
	c := []string{"unittextures/" + t, t}
	base := strings.TrimSuffix(t, path.Ext(t))
	for _, e := range []string{".dds", ".tga", ".png", ".bmp", ".jpg"} {
		c = append(c, "unittextures/"+base+e)
	}
	if p, ok := g.FS.FindFirst(c...); ok {
		return p
	}
	return ""
}

func (g *Game) makeUnit(name string, t luax.Table) *UnitDef {
	cp := t.Sub("customparams")
	u := &UnitDef{
		Name:        name,
		Faction:     factionOf(name),
		HumanName:   g.names[name],
		Description: g.descs[name],
		Object:      g.ResolveModel(t.Str("objectname")),
		Script:      g.ResolveScript(t.Str("script")),
		NormalTex:   cp.Str("normaltex"),
		Subfolder:   cp.Str("subfolder"),
		Speed:       t.Num("speed", 0),
		TurnRate:    t.Num("turnrate", 0),
		CanFly:      t.Bool("canfly"),
		IsBuilder:   t.Num("workertime", 0) > 0 || t.Bool("builder"),
		Activate:    t.Bool("activatewhenbuilt"),
		Raw:         t,
	}
	if u.HumanName == "" {
		u.HumanName = t.Str("name")
	}
	if u.Description == "" {
		u.Description = t.Str("description")
	}
	mc := strings.ToUpper(t.Str("movementclass"))
	u.IsTank = strings.Contains(mc, "TANK")
	u.IsShip = strings.Contains(mc, "BOAT") || strings.Contains(mc, "UBOAT")
	u.IsBuilding = u.Speed == 0 && !u.CanFly
	u.IsFactory = u.IsBuilding && len(t.Sub("buildoptions")) > 0
	u.NumWeapons = len(t.Sub("weapons").Array())
	if u.Object == "" {
		return u
	}
	fd := t.Sub("featuredefs")
	// order: corpse chain dead -> heap
	keys := fd.Keys()
	sort.SliceStable(keys, func(i, j int) bool {
		rank := func(k string) int {
			switch k {
			case "dead":
				return 0
			case "heap":
				return 1
			}
			return 2
		}
		return rank(keys[i]) < rank(keys[j])
	})
	for _, k := range keys {
		f := fd.Sub(k)
		obj := g.ResolveModel(f.Str("object"))
		if obj == "" {
			continue
		}
		u.Wrecks = append(u.Wrecks, Wreck{Key: k, Name: name + "_" + k, Object: obj})
	}
	return u
}

// SortedUnits returns units filtered by factions (empty = all).
func (g *Game) SortedUnits(factions map[string]bool) []*UnitDef {
	var out []*UnitDef
	for _, u := range g.Units {
		if len(factions) > 0 && !factions[u.Faction] {
			continue
		}
		out = append(out, u)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
