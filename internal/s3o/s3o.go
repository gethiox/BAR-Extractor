// Package s3o parses Spring/Recoil S3O model files.
//
// Coordinates are kept in the engine's native space (x left, y up, z
// forward); conversion to Blender space happens in the scene builder.
package s3o

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

type Vec3 [3]float32
type Vec2 [2]float32

type Vertex struct {
	Pos    Vec3
	Normal Vec3
	UV     Vec2 // raw texture coordinate, AO still packed into U
}

// AO returns the ambient occlusion value BAR packs into the fractional
// part of U (see cus_gl4.vert.glsl: fract(uv.x * 16384.0)).
func (v Vertex) AO() float32 {
	f := float64(v.UV[0]) * 16384.0
	return float32(f - math.Floor(f))
}

// CleanUV strips the packed AO bits from U.
func (v Vertex) CleanUV() Vec2 {
	u := math.Floor(float64(v.UV[0])*16384.0) / 16384.0
	return Vec2{float32(u), v.UV[1]}
}

type Piece struct {
	Name     string
	Offset   Vec3 // relative to parent
	Vertices []Vertex
	// Triangles is a flat list of vertex indices (3 per triangle),
	// already converted from strips/quads.
	Triangles []uint32
	Children  []*Piece
	Parent    *Piece
}

type Model struct {
	Radius   float32
	Height   float32
	Mid      Vec3
	Texture1 string
	Texture2 string
	Root     *Piece
}

// Pieces returns all pieces depth-first (parents before children).
func (m *Model) Pieces() []*Piece {
	var out []*Piece
	var walk func(p *Piece)
	walk = func(p *Piece) {
		out = append(out, p)
		for _, c := range p.Children {
			walk(c)
		}
	}
	if m.Root != nil {
		walk(m.Root)
	}
	return out
}

// GlobalOffset returns the piece origin in model space (rest pose).
func (p *Piece) GlobalOffset() Vec3 {
	var o Vec3
	for q := p; q != nil; q = q.Parent {
		o[0] += q.Offset[0]
		o[1] += q.Offset[1]
		o[2] += q.Offset[2]
	}
	return o
}

type reader struct {
	b []byte
}

func (r reader) i32(off int) (int32, error) {
	if off < 0 || off+4 > len(r.b) {
		return 0, fmt.Errorf("read out of range at %d", off)
	}
	return int32(binary.LittleEndian.Uint32(r.b[off:])), nil
}

func (r reader) f32(off int) (float32, error) {
	v, err := r.i32(off)
	return math.Float32frombits(uint32(v)), err
}

func (r reader) str(off int) string {
	if off <= 0 || off >= len(r.b) {
		return ""
	}
	end := bytes.IndexByte(r.b[off:], 0)
	if end < 0 {
		return string(r.b[off:])
	}
	return string(r.b[off : off+end])
}

// Parse decodes an S3O file.
func Parse(data []byte) (*Model, error) {
	if len(data) < 52 || !bytes.HasPrefix(data, []byte("Spring unit")) {
		return nil, errors.New("not an s3o file")
	}
	r := reader{data}
	m := &Model{}
	m.Radius, _ = r.f32(16)
	m.Height, _ = r.f32(20)
	for i := 0; i < 3; i++ {
		m.Mid[i], _ = r.f32(24 + 4*i)
	}
	root, _ := r.i32(36)
	t1, _ := r.i32(44)
	t2, _ := r.i32(48)
	m.Texture1 = r.str(int(t1))
	m.Texture2 = r.str(int(t2))
	var err error
	m.Root, err = parsePiece(r, int(root), nil, 0)
	if err != nil {
		return nil, err
	}
	return m, nil
}

func parsePiece(r reader, off int, parent *Piece, depth int) (*Piece, error) {
	if depth > 64 {
		return nil, errors.New("piece hierarchy too deep")
	}
	var h [13]int32
	for i := range h {
		v, err := r.i32(off + 4*i)
		if err != nil {
			return nil, fmt.Errorf("piece header: %w", err)
		}
		h[i] = v
	}
	p := &Piece{Parent: parent}
	p.Name = r.str(int(h[0]))
	numChildren, childOff := int(h[1]), int(h[2])
	numVerts, vertOff := int(h[3]), int(h[4])
	primType := h[6]
	numIdx, idxOff := int(h[7]), int(h[8])
	for i := 0; i < 3; i++ {
		p.Offset[i] = math.Float32frombits(uint32(h[10+i]))
	}

	if numVerts > 0 {
		if vertOff < 0 || vertOff+numVerts*32 > len(r.b) {
			return nil, fmt.Errorf("piece %q: vertices out of range", p.Name)
		}
		p.Vertices = make([]Vertex, numVerts)
		for i := range p.Vertices {
			base := vertOff + i*32
			var f [8]float32
			for k := 0; k < 8; k++ {
				f[k] = math.Float32frombits(binary.LittleEndian.Uint32(r.b[base+4*k:]))
			}
			v := Vertex{
				Pos:    Vec3{f[0], f[1], f[2]},
				Normal: Vec3{f[3], f[4], f[5]},
				UV:     Vec2{f[6], f[7]},
			}
			n := v.Normal
			l := math.Sqrt(float64(n[0]*n[0] + n[1]*n[1] + n[2]*n[2]))
			if l > 1e-8 && !math.IsNaN(l) {
				v.Normal = Vec3{n[0] / float32(l), n[1] / float32(l), n[2] / float32(l)}
			} else {
				v.Normal = Vec3{0, 1, 0}
			}
			p.Vertices[i] = v
		}
	}

	var idx []int32
	if numIdx > 0 {
		if idxOff < 0 || idxOff+numIdx*4 > len(r.b) {
			return nil, fmt.Errorf("piece %q: indices out of range", p.Name)
		}
		idx = make([]int32, numIdx)
		for i := range idx {
			idx[i] = int32(binary.LittleEndian.Uint32(r.b[idxOff+4*i:]))
		}
	}
	p.Triangles = triangulate(idx, primType, len(p.Vertices))

	for i := 0; i < numChildren; i++ {
		co, err := r.i32(childOff + 4*i)
		if err != nil {
			return nil, err
		}
		c, err := parsePiece(r, int(co), p, depth+1)
		if err != nil {
			return nil, err
		}
		p.Children = append(p.Children, c)
	}
	return p, nil
}

func triangulate(idx []int32, prim int32, nv int) []uint32 {
	var out []uint32
	valid := func(a ...int32) bool {
		for _, x := range a {
			if x < 0 || int(x) >= nv {
				return false
			}
		}
		return a[0] != a[1] && a[1] != a[2] && a[0] != a[2]
	}
	add := func(a, b, c int32) {
		if valid(a, b, c) {
			out = append(out, uint32(a), uint32(b), uint32(c))
		}
	}
	switch prim {
	case 0:
		for i := 0; i+2 < len(idx); i += 3 {
			add(idx[i], idx[i+1], idx[i+2])
		}
	case 1: // triangle strips, -1 terminates a strip
		parity := 0
		for i := 0; i+2 < len(idx); i++ {
			a, b, c := idx[i], idx[i+1], idx[i+2]
			if a == -1 || b == -1 || c == -1 {
				parity = 0
				if a == -1 {
					continue
				}
				continue
			}
			if parity%2 == 0 {
				add(a, b, c)
			} else {
				add(b, a, c)
			}
			parity++
		}
	case 2:
		if len(idx)%4 != 0 {
			return nil
		}
		for i := 0; i < len(idx); i += 4 {
			add(idx[i], idx[i+1], idx[i+2])
			add(idx[i], idx[i+2], idx[i+3])
		}
	}
	return out
}
