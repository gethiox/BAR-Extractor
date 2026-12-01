package atlas

import (
	"image"
	"math"
	"math/rand"
	"testing"
)

// TestRemapSamplesSameTexels checks that every triangle samples exactly the
// same texels from the compact texture as from the source atlas.
func TestRemapSamplesSameTexels(t *testing.T) {
	const W, H = 512, 256
	rnd := rand.New(rand.NewSource(3))
	src := image.NewNRGBA(image.Rect(0, 0, W, H))
	rnd.Read(src.Pix)
	var uv []float32
	for i := 0; i < 60; i++ {
		cx, cy := rnd.Float64(), rnd.Float64()
		for c := 0; c < 3; c++ {
			uv = append(uv, float32(cx+rnd.Float64()*0.1-0.05), float32(cy+rnd.Float64()*0.1-0.05))
		}
	}
	lay := Compute(uv, nil, W, H, Options{Padding: 2, Multiple: 4, MergeSlack: 2})
	if lay == nil {
		t.Fatal("no layout")
	}
	out := lay.Apply(src)
	nuv := lay.RemapUV(uv)
	pix := func(im *image.NRGBA, u, v float64) [4]uint8 {
		w, h := im.Bounds().Dx(), im.Bounds().Dy()
		x := int(math.Floor(u * float64(w)))
		y := int(math.Floor((1 - v) * float64(h)))
		x = ((x % w) + w) % w
		y = ((y % h) + h) % h
		o := im.PixOffset(x, y)
		return [4]uint8{im.Pix[o], im.Pix[o+1], im.Pix[o+2], im.Pix[o+3]}
	}
	for tri := 0; tri < len(uv)/6; tri++ {
		// sample at barycentric interior points
		for _, b := range [][3]float64{{1. / 3, 1. / 3, 1. / 3}, {0.6, 0.2, 0.2}, {0.2, 0.6, 0.2}, {0.2, 0.2, 0.6}} {
			var u0, v0, u1, v1 float64
			for c := 0; c < 3; c++ {
				u0 += b[c] * float64(uv[tri*6+c*2])
				v0 += b[c] * float64(uv[tri*6+c*2+1])
				u1 += b[c] * float64(nuv[tri*6+c*2])
				v1 += b[c] * float64(nuv[tri*6+c*2+1])
			}
			if pix(src, u0, v0) != pix(out, u1, v1) {
				t.Fatalf("triangle %d samples differ", tri)
			}
		}
	}
	if lay.UsedFraction() >= 1 {
		t.Fatalf("no compaction: %.2f", lay.UsedFraction())
	}
}
