package anim

import (
	"math"

	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
)

// Engine-exact piece transform (used to verify the Blender conversion).

type quat struct{ x, y, z, r float64 }

// fromEulerYPR is a verbatim port of CQuaternion::FromEulerYPR.
func fromEulerYPR(a [3]float64) quat {
	sp, cp := math.Sin(a[0]*0.5), math.Cos(a[0]*0.5)
	sy, cy := math.Sin(a[1]*0.5), math.Cos(a[1]*0.5)
	sr, cr := math.Sin(a[2]*0.5), math.Cos(a[2]*0.5)
	return quat{
		cr*cy*sp + cp*sr*sy,
		cp*cr*sy - cy*sp*sr,
		cp*cy*sr - cr*sp*sy,
		cp*cr*cy + sp*sr*sy,
	}
}

func (q quat) mul(o quat) quat {
	cx := q.y*o.z - q.z*o.y
	cy := q.z*o.x - q.x*o.z
	cz := q.x*o.y - q.y*o.x
	return quat{
		q.r*o.x + o.r*q.x + cx,
		q.r*o.y + o.r*q.y + cy,
		q.r*o.z + o.r*q.z + cz,
		q.r*o.r - (q.x*o.x + q.y*o.y + q.z*o.z),
	}
}

func (q quat) rotate(v [3]float64) [3]float64 {
	p := quat{v[0], v[1], v[2], 0}
	c := quat{-q.x, -q.y, -q.z, q.r}
	r := q.mul(p).mul(c)
	return [3]float64{r.x, r.y, r.z}
}

type xform struct {
	t [3]float64
	q quat
	s float64
}

func (a xform) mul(b xform) xform {
	rt := a.q.rotate(b.t)
	return xform{
		t: [3]float64{a.t[0] + a.s*rt[0], a.t[1] + a.s*rt[1], a.t[2] + a.s*rt[2]},
		q: a.q.mul(b.q),
		s: a.s * b.s,
	}
}

func (a xform) apply(v [3]float64) [3]float64 {
	r := a.q.rotate(v)
	return [3]float64{a.t[0] + a.s*r[0], a.t[1] + a.s*r[1], a.t[2] + a.s*r[2]}
}

// EngineVertexCheck bakes the given scenario and returns, for raw frame
// index fi, the engine-space model positions of each piece's first
// vertex (converted to Blender space and scaled), keyed by welded vertex.
func (b *Baker) EngineVertexCheck(u *game.UnitDef, m *unitexport.Model, action string, fi int, firstVerts map[int][3]float64) map[int][3]float64 {
	raws, _, err := b.bakeRaw(u, m)
	if err != nil {
		println("bake error:", err.Error())
		return nil
	}
	var fs *frameState
	for i := range raws {
		if raws[i].name == action && fi < len(raws[i].frames) {
			fs = &raws[i].frames[fi]
		}
	}
	if fs == nil {
		for _, r := range raws {
			println("have action", r.name, len(r.frames))
		}
		return nil
	}
	n := len(m.Pieces)
	world := make([]xform, n)
	for i, p := range m.Pieces {
		pos := [3]float64{p.Offset[0] + fs.pos[i][0], p.Offset[1] + fs.pos[i][1], p.Offset[2] + fs.pos[i][2]}
		local := xform{t: pos, q: fromEulerYPR(fs.rot[i]), s: fs.scale[i]}
		if p.Parent >= 0 {
			world[i] = world[p.Parent].mul(local)
		} else {
			world[i] = local
		}
	}
	out := map[int][3]float64{}
	for vi, lp := range firstVerts {
		pi := int(m.VertPiece[vi])
		if !fs.vis[pi] {
			continue // hidden pieces collapse onto their .vis bone in Blender
		}
		w := world[pi].apply(lp)
		bl := unitexport.ToBlender(w)
		out[vi] = [3]float64{bl[0] * b.opt.Scale, bl[1] * b.opt.Scale, bl[2] * b.opt.Scale}
	}
	return out
}
