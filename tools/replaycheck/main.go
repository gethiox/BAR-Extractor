// replaycheck writes expected Blender-space piece positions for random
// unit/frame samples of a recording; tools/replaycheck.py compares them
// against a baked .blend.
package main

import (
	"encoding/json"
	"math"
	"math/rand"
	"os"
	"strconv"

	"github.com/gethiox/BAR-Extractor/internal/replay"
)

type mat struct {
	r [9]float64
	t [3]float64
}

func qmat(q [4]float64) [9]float64 {
	w, x, y, z := q[0], q[1], q[2], q[3]
	return [9]float64{
		1 - 2*(y*y+z*z), 2 * (x*y + w*z), 2 * (x*z - w*y),
		2 * (x*y - w*z), 1 - 2*(x*x+z*z), 2 * (y*z + w*x),
		2 * (x*z + w*y), 2 * (y*z - w*x), 1 - 2*(x*x+y*y),
	}
}

func mul(a, b mat) mat {
	var o mat
	for c := 0; c < 3; c++ {
		for r := 0; r < 3; r++ {
			s := 0.0
			for k := 0; k < 3; k++ {
				s += a.r[k*3+r] * b.r[c*3+k]
			}
			o.r[c*3+r] = s
		}
	}
	for r := 0; r < 3; r++ {
		o.t[r] = a.t[r]
		for k := 0; k < 3; k++ {
			o.t[r] += a.r[k*3+r] * b.t[k]
		}
	}
	return o
}

func norm(v [3]float64) [3]float64 {
	l := math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2])
	return [3]float64{v[0] / l, v[1] / l, v[2] / l}
}
func cross(a, b [3]float64) [3]float64 {
	return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

type sample struct {
	Unit  string     `json:"unit"`
	Bone  string     `json:"bone"`
	Frame float64    `json:"frame"`
	Pos   [3]float64 `json:"pos"`
}

func main() {
	rec, err := replay.ReadRecording(os.Args[1])
	if err != nil {
		panic(err)
	}
	from, _ := strconv.Atoi(os.Args[2])
	to, _ := strconv.Atoi(os.Args[3])
	n, _ := strconv.Atoi(os.Args[4])
	scale := 0.1
	step := 2.0
	rng := rand.New(rand.NewSource(1))
	var out []sample
	var cands []*replay.UnitTrack
	lives := map[int]int{}
	for _, u := range rec.Units {
		lives[u.ID]++
	}
	for _, u := range rec.Units {
		if lives[u.ID] > 1 {
			continue
		}
		if u.Start <= to && (u.End < 0 || u.End >= from) && len(u.Xform) > 0 {
			cands = append(cands, u)
		}
	}
	names := map[string]bool{}
	for len(out) < n && len(cands) > 0 {
		u := cands[rng.Intn(len(cands))]
		lo := max(u.Start, from)
		hi := to
		if u.End >= 0 && u.End < hi {
			hi = u.End
		}
		if hi < lo {
			continue
		}
		f := lo + rng.Intn(hi-lo+1)
		var xs *replay.XformSample
		for i := range u.Xform {
			if int(u.Xform[i].Frame) <= f {
				xs = &u.Xform[i]
			}
		}
		if xs == nil {
			continue
		}
		fr := norm([3]float64{float64(xs.Front[0]), float64(xs.Front[1]), float64(xs.Front[2])})
		up := norm([3]float64{float64(xs.Up[0]), float64(xs.Up[1]), float64(xs.Up[2])})
		xa := norm(cross(up, fr))
		ya := norm(cross(fr, xa))
		unit := mat{r: [9]float64{xa[0], xa[1], xa[2], ya[0], ya[1], ya[2], fr[0], fr[1], fr[2]},
			t: [3]float64{float64(xs.Pos[0]), float64(xs.Pos[1]), float64(xs.Pos[2])}}
		idx := map[string]int{}
		for i, nm := range u.Def.Pieces {
			idx[nm] = i + 1
		}
		model := map[int]mat{}
		for p := 1; p <= len(u.Def.Pieces); p++ {
			var cur replay.PieceSample
			for _, s := range u.Pieces[p] {
				if int(s.Frame) <= f {
					cur = s
				}
			}
			q := [4]float64{float64(cur.Q[0]) / 32767, float64(cur.Q[1]) / 32767, float64(cur.Q[2]) / 32767, float64(cur.Q[3]) / 32767}
			l := math.Sqrt(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3])
			for i := range q {
				q[i] /= l
			}
			loc := mat{r: qmat(q), t: [3]float64{float64(cur.T[0]) / 32, float64(cur.T[1]) / 32, float64(cur.T[2]) / 32}}
			if par := idx[u.Def.Parents[p-1]]; par > 0 {
				model[p] = mul(model[par], loc)
			} else {
				model[p] = loc
			}
		}
		p := 1 + rng.Intn(len(u.Def.Pieces))
		w := mul(unit, model[p]).t
		name := u.Def.Name + "." + strconv.Itoa(u.ID)
		if names[name+"#"] {
			continue
		}
		_ = names
		bp := [3]float64{(w[0] - float64(rec.MapX)/2) * scale, -(w[2] - float64(rec.MapZ)/2) * scale, w[1] * scale}
		out = append(out, sample{Unit: name, Bone: u.Def.Pieces[p-1], Frame: 1 + float64(f-from)*step, Pos: bp})
	}
	json.NewEncoder(os.Stdout).Encode(out)
}
