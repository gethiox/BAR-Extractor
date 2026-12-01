// atlasdbg prints the UV island rectangles of a unit (compaction debugging).
package main

import (
	"fmt"
	"os"
	"sort"

	"github.com/gethiox/BAR-Extractor/internal/atlas"
	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/textures"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

func main() {
	fs := vfs.New()
	fs.Mount(os.Args[1])
	g, _ := game.Load(fs)
	u := g.Units[os.Args[2]]
	ex := unitexport.New(g, textures.NewCache(fs, "/tmp"), unitexport.DefaultOptions())
	m, err := ex.LoadModel(u.Name, u.Object)
	if err != nil {
		panic(err)
	}
	lay := atlas.Compute(m.CornerUV, m.Tris, 4096, 4096, atlas.Options{Padding: 4, Multiple: 4, MergeSlack: 4})
	ps := lay.Places
	sort.Slice(ps, func(i, j int) bool { return ps[i].Src.W()*ps[i].Src.H() > ps[j].Src.W()*ps[j].Src.H() })
	tot := 0
	for _, p := range ps {
		tot += p.Src.W() * p.Src.H()
	}
	fmt.Printf("%dx%d places=%d sum=%.1f%%\n", lay.W, lay.H, len(ps), 100*float64(tot)/4096/4096)
	for _, p := range ps[:min(8, len(ps))] {
		fmt.Printf("  %v %dx%d\n", p.Src, p.Src.W(), p.Src.H())
	}
}
