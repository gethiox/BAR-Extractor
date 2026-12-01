package replay

import (
	"fmt"
	"io"
	"math"
	"sort"
)

// Hotspot is a place and time with a lot of fighting.
type Hotspot struct {
	From, To int     // game frames
	X, Z     float64 // centre, elmos
	Radius   float64
	Shots    int
	Deaths   int
	Score    float64
}

// FindHotspots clusters weapon fire and deaths into the busiest battles.
func FindHotspots(rec *Recording, window int, cell float64, n int) []Hotspot {
	if window <= 0 {
		window = 30 * 30
	}
	if cell <= 0 {
		cell = 1024
	}
	type key struct{ t, x, z int }
	shots := map[key]int{}
	deaths := map[key]int{}
	for _, p := range rec.Projs {
		if p.Kind != 1 || len(p.Samples) == 0 {
			continue
		}
		s := p.Samples[0]
		shots[key{p.Start / window, int(float64(s.Pos[0]) / cell), int(float64(s.Pos[2]) / cell)}]++
	}
	for _, u := range rec.Units {
		if !u.Died || len(u.Xform) == 0 {
			continue
		}
		s := u.Xform[len(u.Xform)-1]
		deaths[key{u.End / window, int(float64(s.Pos[0]) / cell), int(float64(s.Pos[2]) / cell)}]++
	}
	score := map[key]float64{}
	for k, v := range shots {
		score[k] += float64(v)
	}
	for k, v := range deaths {
		score[k] += 15 * float64(v)
	}
	keys := make([]key, 0, len(score))
	for k := range score {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return score[keys[i]] > score[keys[j]] })
	var out []Hotspot
	used := map[key]bool{}
	for _, k := range keys {
		if len(out) >= n {
			break
		}
		if used[k] {
			continue
		}
		// merge with neighbouring cells/time slots that are also busy
		h := Hotspot{From: k.t * window, To: (k.t + 1) * window}
		var sx, sz, w float64
		for dt := -1; dt <= 1; dt++ {
			for dx := -1; dx <= 1; dx++ {
				for dz := -1; dz <= 1; dz++ {
					kk := key{k.t + dt, k.x + dx, k.z + dz}
					v := score[kk]
					if v < score[k]*0.25 || used[kk] {
						continue
					}
					used[kk] = true
					h.From = min(h.From, kk.t*window)
					h.To = max(h.To, (kk.t+1)*window)
					cx, cz := (float64(kk.x)+0.5)*cell, (float64(kk.z)+0.5)*cell
					sx += cx * v
					sz += cz * v
					w += v
					h.Shots += shots[kk]
					h.Deaths += deaths[kk]
				}
			}
		}
		if w == 0 {
			continue
		}
		h.X, h.Z, h.Score = sx/w, sz/w, w
		h.Radius = cell * 1.2
		out = append(out, h)
	}
	return out
}

func clock(f int) string {
	s := f / 30
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// PrintHotspots writes hotspots with ready-to-use barex flags.
func PrintHotspots(w io.Writer, hs []Hotspot) {
	for i, h := range hs {
		fmt.Fprintf(w, "%2d. %s-%s around (%.0f, %.0f): %d shots, %d units destroyed\n     --from %s --to %s --area %.0f,%.0f,%.0f\n",
			i+1, clock(h.From), clock(h.To), h.X, h.Z, h.Shots, h.Deaths, clock(h.From), clock(h.To), h.X, h.Z, math.Round(h.Radius))
	}
}
