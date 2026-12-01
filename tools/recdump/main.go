package main

import (
	"fmt"
	"os"
	"sort"

	"github.com/gethiox/BAR-Extractor/internal/replay"
)

func main() {
	rec, err := replay.ReadRecording(os.Args[1])
	if err != nil {
		panic(err)
	}
	fmt.Println(rec.Stats())
	byDef := map[string]int{}
	for _, u := range rec.Units {
		byDef[u.Def.Name]++
	}
	type kv struct {
		k string
		v int
	}
	var l []kv
	for k, v := range byDef {
		l = append(l, kv{k, v})
	}
	sort.Slice(l, func(i, j int) bool { return l[i].v > l[j].v })
	fmt.Println(len(l), "types; top:", l[:min(15, len(l))])
	wk := map[string]int{}
	for _, p := range rec.Projs {
		wk[rec.Weapons[p.Weapon]]++
	}
	fmt.Println("proj types", len(wk))
	// sample unit
	for _, u := range rec.Units {
		if u.Def.Name == "armpw" && len(u.Xform) > 100 {
			fmt.Println("armpw", u.ID, u.Start, u.End, len(u.Xform), u.Xform[0])
			for p, s := range u.Pieces {
				fmt.Println("  piece", p, u.Def.Pieces[p-1], "parent", u.Def.Parents[p-1], "samples", len(s), s[0])
			}
			break
		}
	}
	for _, p := range rec.Projs[:5] {
		fmt.Println("proj", p.ID, rec.Weapons[p.Weapon], p.Kind, p.Start, p.End, len(p.Samples), p.Samples[0])
	}
	for _, f := range rec.Features[:3] {
		fmt.Println("feat", f.ID, f.Name, f.Start, f.End, f.Samples[0].M)
	}
}

func init() {
	if len(os.Args) > 2 && os.Args[2] == "heat" {
		rec, err := replay.ReadRecording(os.Args[1])
		if err != nil {
			panic(err)
		}
		// projectile births per minute per 1024-elmo cell
		type key struct{ m, x, z int }
		h := map[key]int{}
		for _, p := range rec.Projs {
			s := p.Samples[0]
			h[key{p.Start / 1800, int(s.Pos[0]) / 1024, int(s.Pos[2]) / 1024}]++
		}
		type kv struct {
			k key
			v int
		}
		var l []kv
		for k, v := range h {
			l = append(l, kv{k, v})
		}
		sort.Slice(l, func(i, j int) bool { return l[i].v > l[j].v })
		for _, e := range l[:min(25, len(l))] {
			fmt.Printf("min %2d cell (%d,%d) center (%d,%d): %d shots\n", e.k.m, e.k.x, e.k.z, e.k.x*1024+512, e.k.z*1024+512, e.v)
		}
		os.Exit(0)
	}
}
