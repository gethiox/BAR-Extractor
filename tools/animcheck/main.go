// animcheck prints engine-exact vertex positions for a unit action frame
// (development tool to verify the Blender armature conversion).
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"

	"github.com/gethiox/BAR-Extractor/internal/anim"
	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/textures"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

func main() {
	fs := vfs.New()
	if err := fs.Mount(os.Args[1]); err != nil {
		panic(err)
	}
	g, _ := game.Load(fs)
	u := g.Units[os.Args[2]]
	action := os.Args[3]
	fi, _ := strconv.Atoi(os.Args[4])
	ex := unitexport.New(g, textures.NewCache(fs, "/tmp"), unitexport.DefaultOptions())
	m, err := ex.LoadModel(u.Name, u.Object)
	if err != nil {
		panic(err)
	}
	// every 7th welded vertex, local position = model rest pos - piece global offset
	first := map[int][3]float64{}
	for vi := 0; vi < len(m.VertPiece); vi += 7 {
		pi := m.VertPiece[vi]
		p := m.Pieces[pi]
		bx, by, bz := float64(m.Positions[vi*3])/0.1, float64(m.Positions[vi*3+1])/0.1, float64(m.Positions[vi*3+2])/0.1
		// back to engine space: engine (x, y, z) = (bx, bz, -by)
		first[vi] = [3]float64{bx - p.Global[0], bz - p.Global[1], -by - p.Global[2]}
	}
	b := anim.NewBaker(g, anim.Options{Seconds: 6, AimHeading: 45, AimPitch: 10, Scale: 0.1})
	res := b.EngineVertexCheck(u, m, action, fi, first)
	out := map[string][3]float64{}
	for k, v := range res {
		out[fmt.Sprint(k)] = v
	}
	json.NewEncoder(os.Stdout).Encode(out)
}
