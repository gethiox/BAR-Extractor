package img

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/draw"
	_ "image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
)

// Decode picks a decoder based on the file extension / magic bytes.
func Decode(name string, data []byte) (*image.NRGBA, error) {
	ext := strings.ToLower(filepath.Ext(name))
	switch {
	case len(data) >= 4 && string(data[:4]) == "DDS ":
		return DecodeDDS(data)
	case ext == ".tga":
		return DecodeTGA(data)
	case len(data) >= 2 && string(data[:2]) == "BM":
		return DecodeBMP(data)
	}
	im, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		if ext == ".dds" {
			return DecodeDDS(data)
		}
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	return ToNRGBA(im), nil
}

func ToNRGBA(im image.Image) *image.NRGBA {
	if n, ok := im.(*image.NRGBA); ok {
		return n
	}
	b := im.Bounds()
	out := image.NewNRGBA(image.Rect(0, 0, b.Dx(), b.Dy()))
	draw.Draw(out, out.Bounds(), im, b.Min, draw.Src)
	return out
}

// DecodeTGA handles uncompressed and RLE truecolor/grayscale TGA files.
func DecodeTGA(d []byte) (*image.NRGBA, error) {
	if len(d) < 18 {
		return nil, errors.New("short TGA")
	}
	idLen := int(d[0])
	cmapType := d[1]
	imgType := d[2]
	cmapLen := int(binary.LittleEndian.Uint16(d[5:]))
	cmapDepth := int(d[7])
	w := int(binary.LittleEndian.Uint16(d[12:]))
	h := int(binary.LittleEndian.Uint16(d[14:]))
	bpp := int(d[16])
	desc := d[17]
	off := 18 + idLen
	if cmapType == 1 {
		off += cmapLen * ((cmapDepth + 7) / 8)
	}
	rle := imgType >= 9
	base := imgType & 7
	if base != 2 && base != 3 {
		return nil, fmt.Errorf("unsupported TGA type %d", imgType)
	}
	bytesPP := bpp / 8
	n := w * h
	raw := make([]byte, n*bytesPP)
	src := d[off:]
	if !rle {
		if len(src) < len(raw) {
			return nil, errors.New("TGA truncated")
		}
		copy(raw, src)
	} else {
		p, o := 0, 0
		for o < len(raw) && p < len(src) {
			hdr := src[p]
			p++
			cnt := int(hdr&0x7f) + 1
			if hdr&0x80 != 0 {
				if p+bytesPP > len(src) {
					break
				}
				for i := 0; i < cnt && o < len(raw); i++ {
					copy(raw[o:], src[p:p+bytesPP])
					o += bytesPP
				}
				p += bytesPP
			} else {
				l := cnt * bytesPP
				if p+l > len(src) {
					l = len(src) - p
				}
				copy(raw[o:], src[p:p+l])
				o += l
				p += l
			}
		}
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	topDown := desc&0x20 != 0
	for y := 0; y < h; y++ {
		sy := y
		if !topDown {
			sy = h - 1 - y
		}
		for x := 0; x < w; x++ {
			s := raw[(sy*w+x)*bytesPP:]
			o := out.PixOffset(x, y)
			switch bytesPP {
			case 1:
				out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = s[0], s[0], s[0], 255
			case 2: // 5551
				v := binary.LittleEndian.Uint16(s)
				r, g, b := uint8((v>>10)&31), uint8((v>>5)&31), uint8(v&31)
				out.Pix[o], out.Pix[o+1], out.Pix[o+2] = r<<3|r>>2, g<<3|g>>2, b<<3|b>>2
				out.Pix[o+3] = 255
			case 3:
				out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = s[2], s[1], s[0], 255
			case 4:
				out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = s[2], s[1], s[0], s[3]
			}
		}
	}
	return out, nil
}

// DecodeBMP handles uncompressed 8/24/32-bit BMP files.
func DecodeBMP(d []byte) (*image.NRGBA, error) {
	if len(d) < 54 {
		return nil, errors.New("short BMP")
	}
	le := binary.LittleEndian
	dataOff := int(le.Uint32(d[10:]))
	hdrSize := int(le.Uint32(d[14:]))
	w := int(int32(le.Uint32(d[18:])))
	h := int(int32(le.Uint32(d[22:])))
	bpp := int(le.Uint16(d[28:]))
	comp := le.Uint32(d[30:])
	if comp != 0 && comp != 3 {
		return nil, fmt.Errorf("unsupported BMP compression %d", comp)
	}
	topDown := h < 0
	if topDown {
		h = -h
	}
	var pal [][4]byte
	if bpp <= 8 {
		po := 14 + hdrSize
		nc := 1 << bpp
		for i := 0; i < nc && po+4*i+4 <= len(d); i++ {
			q := d[po+4*i:]
			pal = append(pal, [4]byte{q[2], q[1], q[0], 255})
		}
	}
	stride := ((w*bpp + 31) / 32) * 4
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		sy := h - 1 - y
		if topDown {
			sy = y
		}
		row := dataOff + sy*stride
		if row+stride > len(d) {
			return nil, errors.New("BMP truncated")
		}
		for x := 0; x < w; x++ {
			o := out.PixOffset(x, y)
			switch bpp {
			case 8:
				c := pal[d[row+x]]
				copy(out.Pix[o:o+4], c[:])
			case 24:
				s := d[row+3*x:]
				out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = s[2], s[1], s[0], 255
			case 32:
				s := d[row+4*x:]
				out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = s[2], s[1], s[0], 255
			default:
				return nil, fmt.Errorf("unsupported BMP bpp %d", bpp)
			}
		}
	}
	return out, nil
}

// PNGCompression selects the zlib level for written textures
// (png.BestSpeed by default; png.DefaultCompression is ~15% smaller).
var pngLevel = png.BestSpeed

func SetPNGCompression(best bool) {
	if best {
		pngLevel = png.BestCompression
	} else {
		pngLevel = png.BestSpeed
	}
}

// SavePNG writes an image (fast compression by default, textures are large).
func SavePNG(path string, im image.Image) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := png.Encoder{CompressionLevel: pngLevel}
	if err := enc.Encode(f, im); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// IsOpaque reports whether every pixel has alpha 255.
func IsOpaque(im *image.NRGBA) bool {
	for i := 3; i < len(im.Pix); i += 4 {
		if im.Pix[i] != 255 {
			return false
		}
	}
	return true
}

// SplitAlpha returns an RGB-opaque copy and a grayscale image of alpha.
func SplitAlpha(im *image.NRGBA) (*image.NRGBA, *image.Gray) {
	b := im.Bounds()
	rgb := image.NewNRGBA(b)
	a := image.NewGray(b)
	for i, j := 0, 0; i < len(im.Pix); i, j = i+4, j+1 {
		rgb.Pix[i], rgb.Pix[i+1], rgb.Pix[i+2], rgb.Pix[i+3] = im.Pix[i], im.Pix[i+1], im.Pix[i+2], 255
		a.Pix[j] = im.Pix[i+3]
	}
	return rgb, a
}
