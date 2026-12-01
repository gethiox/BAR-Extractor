// Package atlas implements "optimized texture usage": given the UV
// coordinates a model uses inside a large shared texture atlas, it finds
// the used regions (UV islands), packs them into a new small texture
// and remaps the UVs.
package atlas

import (
	"image"
	"math"
	"sort"
)

// Options controls compaction.
type Options struct {
	Padding    int  // texels of border copied around every island
	PowerOfTwo bool // round output size up to powers of two
	Multiple   int  // output dimensions are multiples of this (default 4)
	MergeSlack int  // merge rects that are closer than this many texels
}

// Rect in source texel space, half-open [X0,X1) x [Y0,Y1). Y grows down
// (image rows); may extend outside the atlas, sampling wraps.
type Rect struct{ X0, Y0, X1, Y1 int }

func (r Rect) W() int { return r.X1 - r.X0 }
func (r Rect) H() int { return r.Y1 - r.Y0 }

func (r Rect) intersectsGrown(o Rect, g int) bool {
	return r.X0-g < o.X1 && o.X0-g < r.X1 && r.Y0-g < o.Y1 && o.Y0-g < r.Y1
}

func (r Rect) area() int { return max(0, r.W()) * max(0, r.H()) }

func (r Rect) intersect(o Rect) Rect {
	return Rect{max(r.X0, o.X0), max(r.Y0, o.Y0), min(r.X1, o.X1), min(r.Y1, o.Y1)}
}

// shouldMerge decides whether two island rects are packed as one. Merging
// is never required for correctness (overlapping texels are simply
// duplicated); it is done when it saves space: heavy overlap (shared /
// mirrored texture regions) or a union that wastes little area.
func shouldMerge(a, b Rect, slack int) bool {
	if !a.intersectsGrown(b, slack) {
		return false
	}
	in := a.intersect(b)
	small := min(a.area(), b.area())
	if in.W() > 0 && in.H() > 0 && in.area()*4 >= small {
		return true
	}
	u := a.union(b)
	return float64(u.area()) <= 1.1*float64(a.area()+b.area()-max(0, in.area()))
}

func (r Rect) union(o Rect) Rect {
	return Rect{min(r.X0, o.X0), min(r.Y0, o.Y0), max(r.X1, o.X1), max(r.Y1, o.Y1)}
}

// Placement maps a source rect to a destination offset.
type Placement struct {
	Src    Rect
	DX, DY int
}

// Layout is the result of packing.
type Layout struct {
	SrcW, SrcH int
	W, H       int
	Places     []Placement
	// triIsland[i] is the index into Places used by triangle i
	triPlace []int
}

// Compute builds a layout for triangles given per-corner UVs (u,v
// interleaved, 3 corners per triangle, v=1 is the image top) and the mesh
// vertex index of every corner (UV islands are triangles connected through
// shared vertices with identical UVs; corners may be nil to connect by UV
// only).
func Compute(uv []float32, corners []uint32, srcW, srcH int, opt Options) *Layout {
	if opt.Multiple <= 0 {
		opt.Multiple = 4
	}
	nTri := len(uv) / 6
	// --- islands: union triangles sharing a UV corner coordinate
	parent := make([]int, nTri)
	for i := range parent {
		parent[i] = i
	}
	var find func(int) int
	find = func(x int) int {
		for parent[x] != x {
			parent[x] = parent[parent[x]]
			x = parent[x]
		}
		return x
	}
	unite := func(a, b int) {
		a, b = find(a), find(b)
		if a != b {
			parent[a] = b
		}
	}
	type key struct {
		vert int64
		u, v int32
	}
	seen := map[key]int{}
	q := func(f float32, s int) int32 { return int32(math.Round(clampUV(f) * float64(s) * 8)) }
	for t := 0; t < nTri; t++ {
		for c := 0; c < 3; c++ {
			vert := int64(-1)
			if corners != nil {
				vert = int64(corners[t*3+c])
			}
			k := key{vert, q(uv[t*6+c*2], srcW), q(uv[t*6+c*2+1], srcH)}
			if o, ok := seen[k]; ok {
				unite(t, o)
			} else {
				seen[k] = t
			}
		}
	}
	// --- island bounding rects in texel space
	type isl struct {
		r    Rect
		tris []int
	}
	islands := map[int]*isl{}
	for t := 0; t < nTri; t++ {
		minx, miny := math.Inf(1), math.Inf(1)
		maxx, maxy := math.Inf(-1), math.Inf(-1)
		for c := 0; c < 3; c++ {
			x := clampUV(uv[t*6+c*2]) * float64(srcW)
			y := (1 - clampUV(uv[t*6+c*2+1])) * float64(srcH)
			minx, maxx = math.Min(minx, x), math.Max(maxx, x)
			miny, maxy = math.Min(miny, y), math.Max(maxy, y)
		}
		r := Rect{
			int(math.Floor(minx)) - opt.Padding, int(math.Floor(miny)) - opt.Padding,
			int(math.Ceil(maxx)) + opt.Padding, int(math.Ceil(maxy)) + opt.Padding,
		}
		if r.X1 <= r.X0 {
			r.X1 = r.X0 + 1
		}
		if r.Y1 <= r.Y0 {
			r.Y1 = r.Y0 + 1
		}
		root := find(t)
		is, ok := islands[root]
		if !ok {
			is = &isl{r: r}
			islands[root] = is
		} else {
			is.r = is.r.union(r)
		}
		is.tris = append(is.tris, t)
	}
	// --- merge overlapping / nearby rects (shared texels must stay shared)
	var list []*isl
	for _, is := range islands {
		list = append(list, is)
	}
	sort.Slice(list, func(i, j int) bool {
		if list[i].r.Y0 != list[j].r.Y0 {
			return list[i].r.Y0 < list[j].r.Y0
		}
		return list[i].r.X0 < list[j].r.X0
	})
	for changed := true; changed; {
		changed = false
		for i := 0; i < len(list); i++ {
			for j := i + 1; j < len(list); j++ {
				if shouldMerge(list[i].r, list[j].r, opt.MergeSlack) {
					list[i].r = list[i].r.union(list[j].r)
					list[i].tris = append(list[i].tris, list[j].tris...)
					list = append(list[:j], list[j+1:]...)
					j--
					changed = true
				}
			}
		}
	}
	// --- pack
	rects := make([]Rect, len(list))
	for i, is := range list {
		rects[i] = is.r
	}
	w, h, pos := pack(rects, opt)
	if pos == nil {
		return nil
	}
	lay := &Layout{SrcW: srcW, SrcH: srcH, W: w, H: h, triPlace: make([]int, nTri)}
	for i, is := range list {
		lay.Places = append(lay.Places, Placement{Src: is.r, DX: pos[i][0], DY: pos[i][1]})
		for _, t := range is.tris {
			lay.triPlace[t] = i
		}
	}
	return lay
}

// RemapUV converts atlas UVs into the compact texture UV space.
func (l *Layout) RemapUV(uv []float32) []float32 {
	out := make([]float32, len(uv))
	for t := 0; t < len(uv)/6; t++ {
		p := l.Places[l.triPlace[t]]
		for c := 0; c < 3; c++ {
			i := t*6 + c*2
			x := float64(uv[i]) * float64(l.SrcW)
			y := (1 - float64(uv[i+1])) * float64(l.SrcH)
			nx := x - float64(p.Src.X0) + float64(p.DX)
			ny := y - float64(p.Src.Y0) + float64(p.DY)
			out[i] = float32(nx / float64(l.W))
			out[i+1] = float32(1 - ny/float64(l.H))
		}
	}
	return out
}

// Apply builds the compact image from a source atlas. If the source has
// a different resolution than the layout's reference size, rects are
// scaled accordingly (nearest texel).
func (l *Layout) Apply(src *image.NRGBA) *image.NRGBA {
	sw, sh := src.Bounds().Dx(), src.Bounds().Dy()
	sx := float64(sw) / float64(l.SrcW)
	sy := float64(sh) / float64(l.SrcH)
	ow, oh := int(math.Round(float64(l.W)*sx)), int(math.Round(float64(l.H)*sy))
	if ow < 1 {
		ow = 1
	}
	if oh < 1 {
		oh = 1
	}
	out := image.NewNRGBA(image.Rect(0, 0, ow, oh))
	for _, p := range l.Places {
		x0 := int(math.Floor(float64(p.Src.X0) * sx))
		y0 := int(math.Floor(float64(p.Src.Y0) * sy))
		dx0 := int(math.Floor(float64(p.DX) * sx))
		dy0 := int(math.Floor(float64(p.DY) * sy))
		w := int(math.Ceil(float64(p.Src.W()) * sx))
		h := int(math.Ceil(float64(p.Src.H()) * sy))
		for y := 0; y < h; y++ {
			dy := dy0 + y
			if dy < 0 || dy >= oh {
				continue
			}
			syy := ((y0+y)%sh + sh) % sh
			for x := 0; x < w; x++ {
				dx := dx0 + x
				if dx < 0 || dx >= ow {
					continue
				}
				sxx := ((x0+x)%sw + sw) % sw
				so := src.PixOffset(sxx, syy)
				do := out.PixOffset(dx, dy)
				copy(out.Pix[do:do+4], src.Pix[so:so+4])
			}
		}
	}
	return out
}

// UsedFraction reports packed area relative to the source atlas.
func (l *Layout) UsedFraction() float64 {
	return float64(l.W*l.H) / float64(l.SrcW*l.SrcH)
}

// ---------------------------------------------------------------- packing

func roundUp(v, m int) int { return (v + m - 1) / m * m }

func nextPOT(v int) int {
	p := 1
	for p < v {
		p <<= 1
	}
	return p
}

// pack places rects with a MaxRects (best short side fit) packer, trying
// several bin widths and keeping the smallest area.
func pack(rects []Rect, opt Options) (int, int, [][2]int) {
	if len(rects) == 0 {
		return opt.Multiple, opt.Multiple, nil
	}
	area, maxW, maxH := 0, 0, 0
	for _, r := range rects {
		area += r.W() * r.H()
		maxW = max(maxW, r.W())
		maxH = max(maxH, r.H())
	}
	order := make([]int, len(rects))
	for i := range order {
		order[i] = i
	}
	sort.Slice(order, func(a, b int) bool {
		ra, rb := rects[order[a]], rects[order[b]]
		if max(ra.W(), ra.H()) != max(rb.W(), rb.H()) {
			return max(ra.W(), ra.H()) > max(rb.W(), rb.H())
		}
		return ra.W()*ra.H() > rb.W()*rb.H()
	})
	bestArea := math.MaxInt
	var bestW, bestH int
	var best [][2]int
	side := int(math.Sqrt(float64(area)))
	cands := map[int]bool{}
	for f := 0.7; f <= 2.6; f += 0.1 {
		w := roundUp(max(maxW, int(float64(side)*f)), opt.Multiple)
		if opt.PowerOfTwo {
			w = nextPOT(w)
		}
		cands[w] = true
	}
	for w := range cands {
		pos, h, ok := maxRects(rects, order, w)
		if !ok {
			continue
		}
		h = roundUp(max(h, 1), opt.Multiple)
		if opt.PowerOfTwo {
			h = nextPOT(h)
		}
		a := w * h
		// prefer squarer results on ties
		if a < bestArea || (a == bestArea && abs(w-h) < abs(bestW-bestH)) {
			bestArea, bestW, bestH, best = a, w, h, pos
		}
	}
	return bestW, bestH, best
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

type frect struct{ x, y, w, h int }

func maxRects(rects []Rect, order []int, binW int) ([][2]int, int, bool) {
	const binH = 1 << 20
	free := []frect{{0, 0, binW, binH}}
	pos := make([][2]int, len(rects))
	usedH := 0
	for _, idx := range order {
		rw, rh := rects[idx].W(), rects[idx].H()
		bi := -1
		bestY, bestX := math.MaxInt, math.MaxInt
		for i, f := range free {
			if rw <= f.w && rh <= f.h {
				// bottom-left heuristic keeps the bin short
				if f.y < bestY || (f.y == bestY && f.x < bestX) {
					bi, bestY, bestX = i, f.y, f.x
				}
			}
		}
		if bi < 0 {
			return nil, 0, false
		}
		placed := frect{free[bi].x, free[bi].y, rw, rh}
		pos[idx] = [2]int{placed.x, placed.y}
		usedH = max(usedH, placed.y+rh)
		// split free rects
		var nf []frect
		for _, f := range free {
			if !(placed.x < f.x+f.w && placed.x+placed.w > f.x && placed.y < f.y+f.h && placed.y+placed.h > f.y) {
				nf = append(nf, f)
				continue
			}
			if placed.x > f.x {
				nf = append(nf, frect{f.x, f.y, placed.x - f.x, f.h})
			}
			if placed.x+placed.w < f.x+f.w {
				nf = append(nf, frect{placed.x + placed.w, f.y, f.x + f.w - placed.x - placed.w, f.h})
			}
			if placed.y > f.y {
				nf = append(nf, frect{f.x, f.y, f.w, placed.y - f.y})
			}
			if placed.y+placed.h < f.y+f.h {
				nf = append(nf, frect{f.x, placed.y + placed.h, f.w, f.y + f.h - placed.y - placed.h})
			}
		}
		// prune contained rects
		free = free[:0]
		for i, a := range nf {
			contained := false
			for j, b := range nf {
				if i != j && a.x >= b.x && a.y >= b.y && a.x+a.w <= b.x+b.w && a.y+a.h <= b.y+b.h {
					if !(a == b && i < j) {
						contained = true
						break
					}
				}
			}
			if !contained {
				free = append(free, a)
			}
		}
	}
	return pos, usedH, true
}

func clampUV(f float32) float64 {
	v := float64(f)
	if math.IsNaN(v) {
		return 0
	}
	return math.Max(-8, math.Min(8, v))
}
