package replay

import (
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/luax"
)

// WeaponFX describes how a weapon's projectiles and explosions look.
type WeaponFX struct {
	Name   string     `json:"name"`
	Kind   string     `json:"kind"` // shell bolt beam missile flame dgun bomb torpedo lightning piece
	Color  [3]float32 `json:"color"`
	Size   float32    `json:"size"`   // projectile radius, Blender units
	Length float32    `json:"length"` // bolts/missile trails, Blender units
	Thick  float32    `json:"thick"`  // beams, Blender units
	AOE    float32    `json:"aoe"`    // explosion radius, Blender units
	Beam   int        `json:"beam"`   // beam duration (game frames)
}

func num(t luax.Table, k string, def float64) float64 {
	v, ok := t[k]
	if !ok {
		return def
	}
	switch x := v.(type) {
	case float64:
		return x
	case int:
		return float64(x)
	case string:
		if f, err := strconv.ParseFloat(strings.TrimSpace(x), 64); err == nil {
			return f
		}
	case bool:
		if x {
			return 1
		}
		return 0
	}
	return def
}

func str(t luax.Table, k string) string {
	if v, ok := t[k].(string); ok {
		return v
	}
	return ""
}

func color3(t luax.Table, k string, def [3]float32) [3]float32 {
	switch v := t[k].(type) {
	case string:
		f := strings.Fields(v)
		if len(f) >= 3 {
			var c [3]float32
			for i := 0; i < 3; i++ {
				x, _ := strconv.ParseFloat(f[i], 64)
				c[i] = float32(x)
			}
			return c
		}
	case luax.Table:
		var c [3]float32
		for i := 0; i < 3; i++ {
			c[i] = float32(num(v, strconv.Itoa(i+1), float64(def[i])))
		}
		return c
	}
	return def
}

// findWeapon resolves an engine weapon def name ("<unit>_<key>") to its
// table in the unit definitions.
func findWeapon(g *game.Game, name string) (luax.Table, string) {
	name = strings.ToLower(name)
	for i := len(name) - 1; i > 0; i-- {
		if name[i] != '_' {
			continue
		}
		u := g.Units[name[:i]]
		if u == nil || u.Raw == nil {
			continue
		}
		wd, ok := u.Raw["weapondefs"].(luax.Table)
		if !ok {
			continue
		}
		key := name[i+1:]
		for k, v := range wd {
			if strings.ToLower(k) == key {
				if t, ok := v.(luax.Table); ok {
					return t, u.Name
				}
			}
		}
	}
	return nil, ""
}

// MakeWeaponFX derives projectile visuals from the weapon definitions.
func MakeWeaponFX(g *game.Game, names map[int]string, used map[int]bool, scale float64) map[int]*WeaponFX {
	out := map[int]*WeaponFX{}
	for id := range used {
		n := names[id]
		fx := &WeaponFX{Name: n, Kind: "shell", Color: [3]float32{1, 0.6, 0.2}, Size: float32(1.5 * scale), AOE: float32(16 * scale)}
		out[id] = fx
		t, _ := findWeapon(g, n)
		if t == nil {
			continue
		}
		wt := strings.ToLower(str(t, "weapontype"))
		col := color3(t, "rgbcolor", [3]float32{1, 0.6, 0.25})
		aoe := num(t, "areaofeffect", 16)
		fx.AOE = float32(math.Max(aoe*0.5, 6) * scale)
		fx.Color = col
		size := num(t, "size", 0)
		thick := num(t, "thickness", 2)
		switch wt {
		case "lasercannon":
			fx.Kind = "bolt"
			fx.Thick = float32(math.Max(thick, 1) * scale)
			fx.Length = float32(math.Max(num(t, "duration", 0.05)*num(t, "weaponvelocity", 500), 6) * scale)
		case "emgcannon":
			fx.Kind = "bolt"
			fx.Thick = float32(math.Max(size, 1.5) * scale)
			fx.Length = float32(math.Max(size*4, 6) * scale)
		case "beamlaser":
			fx.Kind = "beam"
			fx.Thick = float32(math.Max(thick, 1) * scale)
			fx.Beam = int(math.Max(num(t, "beamtime", 0.1)*30, 2))
			if num(t, "largebeamlaser", 0) > 0 {
				fx.Thick *= 1.5
			}
		case "lightningcannon":
			fx.Kind = "lightning"
			fx.Thick = float32(math.Max(thick, 1) * scale)
			fx.Beam = int(math.Max(num(t, "duration", 0.1)*30, 3))
			fx.Color = color3(t, "rgbcolor", [3]float32{0.6, 0.7, 1})
		case "missilelauncher", "starburstlauncher":
			fx.Kind = "missile"
			fx.Size = float32(math.Max(size, 2) * scale)
			fx.Length = float32(20 * scale)
			if fx.Color == [3]float32{1, 0.6, 0.25} || wt == "missilelauncher" {
				fx.Color = [3]float32{1, 0.7, 0.35}
			}
		case "torpedolauncher":
			fx.Kind = "torpedo"
			fx.Size = float32(2 * scale)
		case "flame":
			fx.Kind = "flame"
			fx.Size = float32(math.Max(size, 8) * scale)
			fx.Color = [3]float32{1, 0.45, 0.1}
		case "dgun":
			fx.Kind = "dgun"
			fx.Size = float32(math.Max(size, 8) * scale)
			fx.Color = [3]float32{1, 0.5, 0.15}
		case "aircraftbomb":
			fx.Kind = "bomb"
			fx.Size = float32(math.Max(size, 3) * scale)
		default: // cannon
			fx.Kind = "shell"
			if size <= 0 {
				size = 2 + math.Min(aoe*0.05, 3)
			}
			fx.Size = float32(size * scale)
		}
	}
	return out
}

// --------------------------------------------------------------- pooling

// FXPool is a set of reusable objects that show one kind of effect.
type FXPool struct {
	Kind    string      `json:"kind"`
	Weapon  string      `json:"weapon,omitempty"`
	Color   [3]float32  `json:"color"`
	Size    float32     `json:"size"`
	Length  float32     `json:"length"`
	Thick   float32     `json:"thick"`
	Objects []*FXObject `json:"objects"`
}

type FXObject struct {
	Loc   *Channel `json:"l,omitempty"`
	Rot   *Channel `json:"r,omitempty"`
	Scale *Channel `json:"s,omitempty"`
	Power *Channel `json:"p,omitempty"` // emission / light energy multiplier
	Count int      `json:"n"`
}

// fxEvent is one use of a pooled object: keyed by game frame.
type fxEvent struct {
	start, end int // game frames, inclusive
	frames     []int
	loc        [][]float64
	rot        [][]float64
	scale      [][]float64
	power      [][]float64
}

type poolBuilder struct {
	kind string
	pool *FXPool
	evs  []*fxEvent
}

func (b *baker) emitPool(pb *poolBuilder) *FXPool {
	sort.Slice(pb.evs, func(i, j int) bool { return pb.evs[i].start < pb.evs[j].start })
	var slots [][]*fxEvent
	var freeAt []int
	for _, e := range pb.evs {
		placed := false
		for i := range slots {
			if freeAt[i] < e.start-1 {
				slots[i] = append(slots[i], e)
				freeAt[i] = e.end + 1
				placed = true
				break
			}
		}
		if !placed {
			slots = append(slots, []*fxEvent{e})
			freeAt = append(freeAt, e.end+1)
		}
	}
	for _, evs := range slots {
		var k struct {
			f          []int
			l, r, s, p [][]float64
		}
		zero3 := []float64{0, 0, 0}
		for _, e := range evs {
			// hidden right before and after each use
			if e.start-1 >= b.f0 {
				k.f = append(k.f, e.start-1)
				k.l = append(k.l, e.loc[0])
				k.r = append(k.r, e.rot[0])
				k.s = append(k.s, zero3)
				k.p = append(k.p, []float64{0})
			}
			for i, f := range e.frames {
				k.f = append(k.f, f)
				k.l = append(k.l, e.loc[i])
				k.r = append(k.r, e.rot[i])
				k.s = append(k.s, e.scale[i])
				if e.power != nil {
					k.p = append(k.p, e.power[i])
				} else {
					k.p = append(k.p, []float64{1})
				}
			}
			last := len(e.frames) - 1
			k.f = append(k.f, e.end+1)
			k.l = append(k.l, e.loc[last])
			k.r = append(k.r, e.rot[last])
			k.s = append(k.s, zero3)
			k.p = append(k.p, []float64{0})
		}
		// keys can collide when an event ends exactly where the next
		// starts; keep the later value
		obj := &FXObject{Count: len(evs)}
		f, l, r, s, p := dedupe5(k.f, k.l, k.r, k.s, k.p)
		continuity(r)
		obj.Loc = b.keysChannel(f, l, b.opt.TolLoc)
		obj.Rot = b.keysChannel(f, r, b.opt.TolRot)
		obj.Scale = b.keysChannel(f, s, 1e-5)
		if pb.kind == "explosion" || pb.kind == "light" || pb.kind == "flash" || pb.kind == "smoke" {
			obj.Power = b.keysChannel(f, p, 1e-3)
		}
		pb.pool.Objects = append(pb.pool.Objects, obj)
	}
	return pb.pool
}

func dedupe5(f []int, a, b2, c, d [][]float64) ([]int, [][]float64, [][]float64, [][]float64, [][]float64) {
	idx := make([]int, len(f))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(i, j int) bool { return f[idx[i]] < f[idx[j]] })
	var of []int
	var oa, ob, oc, od [][]float64
	for _, i := range idx {
		if n := len(of); n > 0 && of[n-1] == f[i] {
			oa[n-1], ob[n-1], oc[n-1], od[n-1] = a[i], b2[i], c[i], d[i]
			continue
		}
		of = append(of, f[i])
		oa = append(oa, a[i])
		ob = append(ob, b2[i])
		oc = append(oc, c[i])
		od = append(od, d[i])
	}
	return of, oa, ob, oc, od
}

// keysChannel writes explicit keys (already holding values where needed).
func (b *baker) keysChannel(f []int, v [][]float64, tol float64) *Channel {
	k := keyed{}
	for i := range f {
		k.frames = append(k.frames, float64(f[i]))
		k.vals = append(k.vals, v[i])
	}
	return b.channel(k, tol)
}

// quaternion rotating +Y onto dir (Blender space)
func quatYTo(d [3]float64) []float64 {
	d = normalize(d)
	if d == [3]float64{} {
		return []float64{1, 0, 0, 0}
	}
	// half-way quaternion between (0,1,0) and d
	dot := d[1]
	if dot < -0.999999 {
		return []float64{0, 0, 0, 1}
	}
	ax := cross([3]float64{0, 1, 0}, d)
	q := []float64{1 + dot, ax[0], ax[1], ax[2]}
	l := math.Sqrt(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3])
	for i := range q {
		q[i] /= l
	}
	return q
}

func (b *baker) vel(v [3]float32) [3]float64 {
	return cvt([3]float64{float64(v[0]), float64(v[1]), float64(v[2])})
}

// BakeFX turns projectiles and deaths into pooled effect objects.
func (b *baker) bakeFX(rec *Recording, fx map[int]*WeaponFX, unitRadius map[string]float64, from, to int) []*FXPool {
	pools := map[string]*poolBuilder{}
	get := func(key, kind string, w *WeaponFX) *poolBuilder {
		p := pools[key]
		if p == nil {
			p = &poolBuilder{kind: kind, pool: &FXPool{Kind: kind}}
			if w != nil {
				p.pool.Weapon = w.Name
				p.pool.Color = w.Color
				p.pool.Size = w.Size
				p.pool.Length = w.Length
				p.pool.Thick = w.Thick
			}
			pools[key] = p
		}
		return p
	}
	type boom struct {
		frame  int
		pos    [3]float64
		radius float64
		color  [3]float32
		unit   bool
	}
	var booms []boom
	s := b.opt.Scale
	for _, p := range rec.Projs {
		if len(p.Samples) == 0 {
			continue
		}
		end := p.End
		if end < 0 {
			end = int(p.Samples[len(p.Samples)-1].Frame)
		}
		if end < from || p.Start > to {
			continue
		}
		var w *WeaponFX
		if p.Kind == 2 || p.Weapon < 0 {
			w = &WeaponFX{Name: "debris", Kind: "piece", Color: [3]float32{1, 0.45, 0.1}, Size: float32(2.5 * s)}
		} else {
			w = fx[p.Weapon]
			if w == nil {
				continue
			}
		}
		ev := &fxEvent{}
		if w.Kind == "beam" || w.Kind == "lightning" {
			s0 := p.Samples[0]
			a := b.toWorld(s0.Pos)
			endp := [3]float32{s0.Pos[0] + s0.Vel[0], s0.Pos[1] + s0.Vel[1], s0.Pos[2] + s0.Vel[2]}
			e := b.toWorld(endp)
			d := [3]float64{e[0] - a[0], e[1] - a[1], e[2] - a[2]}
			l := math.Sqrt(d[0]*d[0] + d[1]*d[1] + d[2]*d[2])
			if l < 1e-6 {
				continue
			}
			q := quatYTo(d)
			mid := []float64{(a[0] + e[0]) / 2, (a[1] + e[1]) / 2, (a[2] + e[2]) / 2}
			dur := max(w.Beam, end-p.Start+1)
			st := max(p.Start, from)
			en := min(st+dur-1, to)
			for f := st; f <= en; f++ {
				// beams fade by thinning out
				fade := 1 - float64(f-st)/float64(dur+1)
				ev.frames = append(ev.frames, f)
				ev.loc = append(ev.loc, mid)
				ev.rot = append(ev.rot, q)
				ev.scale = append(ev.scale, []float64{fade, l, fade})
			}
			ev.start, ev.end = st, en
			if len(ev.frames) > 0 {
				get("w"+w.Name, w.Kind, w).evs = append(get("w"+w.Name, w.Kind, w).evs, ev)
				if p.Start >= from {
					booms = append(booms, boom{frame: p.Start, pos: e, radius: float64(w.AOE) * 0.6, color: w.Color})
				}
			}
			continue
		}
		if p.Kind == 1 && p.Start >= from && w.Kind != "piece" && w.Kind != "flame" {
			s0 := p.Samples[0]
			fl := get("flash", "flash", nil)
			fl.pool.Color = [3]float32{1, 0.75, 0.4}
			fe := &fxEvent{start: p.Start, end: min(p.Start+2, to)}
			pos := b.toWorld(s0.Pos)
			r := math.Min(math.Max(float64(w.Size)*1.6, 0.1), 0.7)
			for f := fe.start; f <= fe.end; f++ {
				t := float64(f-fe.start) / 3
				fe.frames = append(fe.frames, f)
				fe.loc = append(fe.loc, pos[:])
				fe.rot = append(fe.rot, []float64{1, 0, 0, 0})
				sc := r * (1 + t)
				fe.scale = append(fe.scale, []float64{sc, sc, sc})
				fe.power = append(fe.power, []float64{1 - t})
			}
			fl.evs = append(fl.evs, fe)
		}
		for _, sm := range p.Samples {
			f := int(sm.Frame)
			if f < from || f > to {
				continue
			}
			pos := b.toWorld(sm.Pos)
			ev.frames = append(ev.frames, f)
			ev.loc = append(ev.loc, pos[:])
			ev.rot = append(ev.rot, quatYTo(b.vel(sm.Vel)))
			ev.scale = append(ev.scale, []float64{1, 1, 1})
		}
		if len(ev.frames) == 0 {
			continue
		}
		ev.start, ev.end = ev.frames[0], ev.frames[len(ev.frames)-1]
		key := "w" + w.Name
		get(key, w.Kind, w).evs = append(get(key, w.Kind, w).evs, ev)
		if p.End >= 0 && p.End <= to && w.Kind != "piece" {
			last := p.Samples[len(p.Samples)-1]
			pos := b.toWorld(last.Pos)
			booms = append(booms, boom{frame: p.End, pos: pos, radius: float64(w.AOE), color: w.Color})
		}
	}
	// unit deaths
	for _, u := range rec.Units {
		if !u.Died || u.End < from || u.End > to || len(u.Xform) == 0 {
			continue
		}
		last := u.Xform[len(u.Xform)-1]
		pos := b.toWorld(last.Pos)
		r := unitRadius[u.Def.Name]
		if r <= 0 {
			r = 20
		}
		pos[2] += r * 0.3 * s
		booms = append(booms, boom{frame: u.End, pos: pos, radius: math.Max(r*0.9, 12) * s, color: [3]float32{1, 0.55, 0.2}, unit: true})
	}
	// explosions: fireball (scale up, fade), plus a light for bigger ones
	fire := get("explosion", "explosion", nil)
	fire.pool.Color = [3]float32{1, 0.55, 0.2}
	smoke := get("smoke", "smoke", nil)
	smoke.pool.Color = [3]float32{0.22, 0.21, 0.2}
	light := get("light", "light", nil)
	light.pool.Color = [3]float32{1, 0.6, 0.3}
	sort.Slice(booms, func(i, j int) bool { return booms[i].frame < booms[j].frame })
	type puff struct {
		frame int
		pos   [3]float64
		r     float64
	}
	var recent []puff
	for _, bm := range booms {
		dur := 6 + int(math.Min(bm.radius/s/8, 14))
		if bm.unit {
			dur += 6
		}
		ev := &fxEvent{start: bm.frame, end: min(bm.frame+dur, to)}
		lev := &fxEvent{start: ev.start, end: ev.end}
		for f := ev.start; f <= ev.end; f++ {
			t := float64(f-bm.frame) / float64(dur)
			sc := bm.radius * (0.35 + 0.65*math.Sqrt(t))
			pw := math.Pow(1-t, 1.6)
			ev.frames = append(ev.frames, f)
			ev.loc = append(ev.loc, bm.pos[:])
			ev.rot = append(ev.rot, []float64{1, 0, 0, 0})
			ev.scale = append(ev.scale, []float64{sc, sc, sc})
			ev.power = append(ev.power, []float64{pw})
			lev.frames = append(lev.frames, f)
			lev.loc = append(lev.loc, bm.pos[:])
			lev.rot = append(lev.rot, []float64{1, 0, 0, 0})
			lev.scale = append(lev.scale, []float64{1, 1, 1})
			lev.power = append(lev.power, []float64{pw * bm.radius / s})
		}
		fire.evs = append(fire.evs, ev)
		// smoke: rises and spreads after the flash
		// one smoke puff per spot: repeated hits on the same place would
		// stack dozens of puffs into an opaque blob
		dup := false
		k := 0
		for _, p := range recent {
			if bm.frame-p.frame > 45 {
				continue
			}
			recent[k] = p
			k++
			dx, dy, dz := p.pos[0]-bm.pos[0], p.pos[1]-bm.pos[1], p.pos[2]-bm.pos[2]
			if math.Sqrt(dx*dx+dy*dy+dz*dz) < math.Max(p.r, bm.radius)*1.2 && bm.radius <= p.r*1.5 {
				dup = true
			}
		}
		recent = recent[:k]
		if bm.radius/s >= 20 && !dup {
			recent = append(recent, puff{bm.frame, bm.pos, bm.radius})
			sd := 40 + int(math.Min(bm.radius/s, 60))
			sev := &fxEvent{start: bm.frame + 2, end: min(bm.frame+2+sd, to)}
			for f := sev.start; f <= sev.end; f++ {
				t := float64(f-sev.start) / float64(sd)
				sc := bm.radius * (0.5 + 1.1*math.Sqrt(t))
				p := []float64{bm.pos[0], bm.pos[1], bm.pos[2] + bm.radius*1.4*t}
				sev.frames = append(sev.frames, f)
				sev.loc = append(sev.loc, p)
				sev.rot = append(sev.rot, []float64{1, 0, 0, 0})
				sev.scale = append(sev.scale, []float64{sc, sc, sc * 0.8})
				sev.power = append(sev.power, []float64{math.Min(1, 3*t) * (1 - t)})
			}
			if len(sev.frames) > 0 {
				smoke.evs = append(smoke.evs, sev)
			}
		}
		if bm.radius/s >= 14 {
			light.evs = append(light.evs, lev)
		}
	}
	keys := make([]string, 0, len(pools))
	for k := range pools {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var out []*FXPool
	for _, k := range keys {
		pb := pools[k]
		if len(pb.evs) == 0 {
			continue
		}
		out = append(out, b.emitPool(pb))
	}
	return out
}

func (p *FXPool) String() string {
	return fmt.Sprintf("%s %s x%d", p.Kind, p.Weapon, len(p.Objects))
}

type BakeProj struct{}
type BakeExplosion struct{}

// ShieldInfo returns the shield radius and max power of a unit type, from
// its first Shield weapon (0, 0 when it has none).
func ShieldInfo(g *game.Game, unit string) (radius, power float64) {
	u := g.Units[unit]
	if u == nil || u.Raw == nil {
		return 0, 0
	}
	wd, ok := u.Raw["weapondefs"].(luax.Table)
	if !ok {
		return 0, 0
	}
	for _, v := range wd {
		t, ok := v.(luax.Table)
		if !ok || strings.ToLower(str(t, "weapontype")) != "shield" {
			continue
		}
		if sh, ok := t["shield"].(luax.Table); ok {
			return num(sh, "radius", 0), num(sh, "power", 0)
		}
		return num(t, "shieldradius", 0), num(t, "shieldpower", 0)
	}
	return 0, 0
}
