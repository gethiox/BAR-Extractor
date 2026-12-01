// Package unitexport converts BAR unit/feature models (S3O), their
// textures and baked script animations into scene objects.
package unitexport

import (
	"fmt"
	"math"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/s3o"
)

// ToBlender converts an engine-space vector (x left, y up, z forward)
// into Blender space (z up, -y forward).
func ToBlender(v [3]float64) [3]float64 { return [3]float64{v[0], -v[2], v[1]} }

type Piece struct {
	Name    string
	Parent  int
	Offset  [3]float64 // engine space, relative to parent
	Global  [3]float64 // engine space, model space rest position
	NumTris int
}

// Model is a triangulated, welded model in Blender space.
type Model struct {
	Name       string
	Pieces     []Piece
	Positions  []float32 // xyz per welded vertex (Blender space, scaled)
	VertPiece  []int32   // owning piece per welded vertex
	Tris       []uint32
	CornerN    []float32 // per corner normal (xyz)
	CornerUV   []float32 // per corner uv (atlas space, AO stripped)
	CornerAO   []float32
	Tex1       string
	Tex2       string
	Radius     float64
	Height     float64
	Mid        [3]float64
	Scale      float64
	MinB, MaxB [3]float64 // Blender-space bounds
	// VisMinB/VisMaxB: bounds of pieces visible in the rest state (set by
	// AddUnit once script-hidden pieces are known).
	VisMinB, VisMaxB [3]float64
}

// ComputeVisibleBounds sets VisMinB/VisMaxB ignoring hidden pieces.
func (m *Model) ComputeVisibleBounds(hidden map[int]bool) {
	for a := 0; a < 3; a++ {
		m.VisMinB[a], m.VisMaxB[a] = math.Inf(1), math.Inf(-1)
	}
	n := 0
	for v, p := range m.VertPiece {
		if hidden[int(p)] {
			continue
		}
		for a := 0; a < 3; a++ {
			x := float64(m.Positions[v*3+a])
			m.VisMinB[a] = math.Min(m.VisMinB[a], x)
			m.VisMaxB[a] = math.Max(m.VisMaxB[a], x)
		}
		n++
	}
	if n == 0 {
		m.VisMinB, m.VisMaxB = m.MinB, m.MaxB
	}
}

func (m *Model) PieceIndex(name string) int {
	for i, p := range m.Pieces {
		if strings.EqualFold(p.Name, name) {
			return i
		}
	}
	return -1
}

// FromS3O builds a Model.
func FromS3O(name string, sm *s3o.Model, scale float64) (*Model, error) {
	if sm.Root == nil {
		return nil, fmt.Errorf("model has no root piece")
	}
	m := &Model{Name: name, Tex1: sm.Texture1, Tex2: sm.Texture2, Radius: float64(sm.Radius), Height: float64(sm.Height), Scale: scale,
		Mid: [3]float64{float64(sm.Mid[0]), float64(sm.Mid[1]), float64(sm.Mid[2])}}
	for i := range m.MinB {
		m.MinB[i] = math.Inf(1)
		m.MaxB[i] = math.Inf(-1)
	}
	pieces := sm.Pieces()
	index := map[*s3o.Piece]int{}
	for i, p := range pieces {
		index[p] = i
	}
	type wkey struct{ x, y, z uint32 }
	for i, p := range pieces {
		par := -1
		if p.Parent != nil {
			par = index[p.Parent]
		}
		g := p.GlobalOffset()
		pc := Piece{
			Name:    p.Name,
			Parent:  par,
			Offset:  [3]float64{float64(p.Offset[0]), float64(p.Offset[1]), float64(p.Offset[2])},
			Global:  [3]float64{float64(g[0]), float64(g[1]), float64(g[2])},
			NumTris: len(p.Triangles) / 3,
		}
		m.Pieces = append(m.Pieces, pc)
		weld := map[wkey]uint32{}
		remap := make([]uint32, len(p.Vertices))
		for vi, v := range p.Vertices {
			k := wkey{math.Float32bits(v.Pos[0]), math.Float32bits(v.Pos[1]), math.Float32bits(v.Pos[2])}
			if w, ok := weld[k]; ok {
				remap[vi] = w
				continue
			}
			idx := uint32(len(m.Positions) / 3)
			weld[k] = idx
			remap[vi] = idx
			b := ToBlender([3]float64{
				(float64(v.Pos[0]) + pc.Global[0]) * scale,
				(float64(v.Pos[1]) + pc.Global[1]) * scale,
				(float64(v.Pos[2]) + pc.Global[2]) * scale,
			})
			for a := 0; a < 3; a++ {
				m.MinB[a] = math.Min(m.MinB[a], b[a])
				m.MaxB[a] = math.Max(m.MaxB[a], b[a])
			}
			m.Positions = append(m.Positions, float32(b[0]), float32(b[1]), float32(b[2]))
			m.VertPiece = append(m.VertPiece, int32(i))
		}
		for t := 0; t+2 < len(p.Triangles); t += 3 {
			a, b, c := remap[p.Triangles[t]], remap[p.Triangles[t+1]], remap[p.Triangles[t+2]]
			if a == b || b == c || a == c {
				continue // collapsed after welding
			}
			m.Tris = append(m.Tris, a, b, c)
			for k := 0; k < 3; k++ {
				v := p.Vertices[p.Triangles[t+k]]
				n := ToBlender([3]float64{float64(v.Normal[0]), float64(v.Normal[1]), float64(v.Normal[2])})
				m.CornerN = append(m.CornerN, float32(n[0]), float32(n[1]), float32(n[2]))
				uv := v.CleanUV()
				m.CornerUV = append(m.CornerUV, uv[0], uv[1])
				m.CornerAO = append(m.CornerAO, v.AO())
			}
		}
	}
	if len(m.Positions) == 0 {
		m.MinB = [3]float64{-1, -1, 0}
		m.MaxB = [3]float64{1, 1, 1}
	}
	m.fixWinding()
	return m, nil
}

// fixWinding makes triangle winding agree with the supplied vertex
// normals (Blender derives face orientation from winding; S3O files are
// not always consistent). Triangles whose geometric normal opposes the
// average corner normal are flipped.
func (m *Model) fixWinding() {
	nt := len(m.Tris) / 3
	for t := 0; t < nt; t++ {
		ia, ib, ic := m.Tris[t*3], m.Tris[t*3+1], m.Tris[t*3+2]
		p := func(i uint32) [3]float64 {
			return [3]float64{float64(m.Positions[i*3]), float64(m.Positions[i*3+1]), float64(m.Positions[i*3+2])}
		}
		a, b, c := p(ia), p(ib), p(ic)
		e1 := [3]float64{b[0] - a[0], b[1] - a[1], b[2] - a[2]}
		e2 := [3]float64{c[0] - a[0], c[1] - a[1], c[2] - a[2]}
		fn := [3]float64{e1[1]*e2[2] - e1[2]*e2[1], e1[2]*e2[0] - e1[0]*e2[2], e1[0]*e2[1] - e1[1]*e2[0]}
		var avg [3]float64
		for k := 0; k < 3; k++ {
			for a := 0; a < 3; a++ {
				avg[a] += float64(m.CornerN[(t*3+k)*3+a])
			}
		}
		d := fn[0]*avg[0] + fn[1]*avg[1] + fn[2]*avg[2]
		if d < 0 {
			// swap corners 1 and 2 (and their attributes)
			m.Tris[t*3+1], m.Tris[t*3+2] = m.Tris[t*3+2], m.Tris[t*3+1]
			swap := func(s []float32, stride int) {
				i1, i2 := (t*3+1)*stride, (t*3+2)*stride
				for a := 0; a < stride; a++ {
					s[i1+a], s[i2+a] = s[i2+a], s[i1+a]
				}
			}
			swap(m.CornerN, 3)
			swap(m.CornerUV, 2)
			swap(m.CornerAO, 1)
		}
	}
}
