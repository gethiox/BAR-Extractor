package img

import (
	"encoding/binary"
	"errors"
	"image"
	"math"
)

// DecodeDDSCube decodes the top mip of all six faces of a cubemap DDS in
// the order +X, -X, +Y, -Y, +Z, -Z.
func DecodeDDSCube(data []byte) ([6]*image.NRGBA, error) {
	var faces [6]*image.NRGBA
	if len(data) < 128 || string(data[:4]) != "DDS " {
		return faces, errors.New("not a DDS file")
	}
	le := binary.LittleEndian
	h := int(le.Uint32(data[12:]))
	w := int(le.Uint32(data[16:]))
	mips := int(le.Uint32(data[28:]))
	if mips < 1 {
		mips = 1
	}
	caps2 := le.Uint32(data[112:])
	if caps2&0x200 == 0 {
		return faces, errors.New("not a cubemap")
	}
	fourCC := string(data[84:88])
	var blockSize int
	switch fourCC {
	case "DXT1":
		blockSize = 8
	case "DXT3", "DXT5":
		blockSize = 16
	default:
		return faces, errors.New("unsupported cubemap format " + fourCC)
	}
	faceBytes := 0
	mw, mh := w, h
	for i := 0; i < mips; i++ {
		faceBytes += max(1, (mw+3)/4) * max(1, (mh+3)/4) * blockSize
		mw, mh = max(1, mw/2), max(1, mh/2)
	}
	top := ((w + 3) / 4) * ((h + 3) / 4) * blockSize
	hdr := make([]byte, 128)
	copy(hdr, data[:128])
	binary.LittleEndian.PutUint32(hdr[112:], 0) // plain 2D
	for f := 0; f < 6; f++ {
		off := 128 + f*faceBytes
		if off+top > len(data) {
			return faces, errors.New("cubemap truncated")
		}
		buf := append(append([]byte{}, hdr...), data[off:off+top]...)
		im, err := DecodeDDS(buf)
		if err != nil {
			return faces, err
		}
		faces[f] = im
	}
	return faces, nil
}

// CubeToEquirect projects a cubemap (engine axes: y up) to an
// equirectangular panorama in Blender's world convention (z up, the
// engine's +z = Blender -y).
func CubeToEquirect(faces [6]*image.NRGBA, w, h int) *image.NRGBA {
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	fs := faces[0].Bounds().Dx()
	sample := func(f int, u, v float64) [4]uint8 {
		im := faces[f]
		x := int(math.Min(float64(fs-1), math.Max(0, u*float64(fs))))
		y := int(math.Min(float64(fs-1), math.Max(0, v*float64(fs))))
		o := im.PixOffset(x, y)
		return [4]uint8{im.Pix[o], im.Pix[o+1], im.Pix[o+2], 255}
	}
	for j := 0; j < h; j++ {
		// row 0 is the top of the image (v = 1 in Blender)
		lat := (0.5 - (float64(j)+0.5)/float64(h)) * math.Pi
		for i := 0; i < w; i++ {
			lon := ((float64(i)+0.5)/float64(w) - 0.5) * 2 * math.Pi
			// Blender equirect: u = atan2(y, -x)/2pi + 0.5
			bx := -math.Cos(lat) * math.Cos(lon)
			by := math.Cos(lat) * math.Sin(lon)
			bz := math.Sin(lat)
			// to engine axes
			x, y, z := bx, bz, -by
			ax, ay, az := math.Abs(x), math.Abs(y), math.Abs(z)
			var f int
			var sc, tc, ma float64
			switch {
			case ax >= ay && ax >= az:
				ma = ax
				if x > 0 {
					f, sc, tc = 0, -z, -y
				} else {
					f, sc, tc = 1, z, -y
				}
			case ay >= az:
				ma = ay
				if y > 0 {
					f, sc, tc = 2, x, z
				} else {
					f, sc, tc = 3, x, -z
				}
			default:
				ma = az
				if z > 0 {
					f, sc, tc = 4, x, -y
				} else {
					f, sc, tc = 5, -x, -y
				}
			}
			u := (sc/ma + 1) / 2
			v := (tc/ma + 1) / 2
			c := sample(f, u, v)
			o := out.PixOffset(i, j)
			copy(out.Pix[o:o+4], c[:])
		}
	}
	return out
}
