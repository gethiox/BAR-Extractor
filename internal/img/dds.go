// Package img decodes the texture formats used by Spring/Recoil content
// (DDS with DXT1/3/5, BC4/5, BC7-less uncompressed variants, TGA, BMP,
// PNG, JPEG) into *image.NRGBA.
package img

import (
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
)

const (
	ddpfAlphaPixels = 0x1
	ddpfFourCC      = 0x4
	ddpfRGB         = 0x40
	ddpfLuminance   = 0x20000
)

// DecodeDDS decodes the top mip level of a DDS file.
func DecodeDDS(data []byte) (*image.NRGBA, error) {
	if len(data) < 128 || string(data[0:4]) != "DDS " {
		return nil, errors.New("not a DDS file")
	}
	le := binary.LittleEndian
	h := int(le.Uint32(data[12:]))
	w := int(le.Uint32(data[16:]))
	pfFlags := le.Uint32(data[80:])
	fourCC := string(data[84:88])
	bpp := int(le.Uint32(data[88:]))
	rMask, gMask, bMask, aMask := le.Uint32(data[92:]), le.Uint32(data[96:]), le.Uint32(data[100:]), le.Uint32(data[104:])
	off := 128
	if w <= 0 || h <= 0 || w > 32768 || h > 32768 {
		return nil, fmt.Errorf("bad DDS size %dx%d", w, h)
	}
	body := data[off:]

	if pfFlags&ddpfFourCC != 0 {
		switch fourCC {
		case "DXT1":
			return decodeBlocks(body, w, h, 8, decodeDXT1Block)
		case "DXT2", "DXT3":
			return decodeBlocks(body, w, h, 16, decodeDXT3Block)
		case "DXT4", "DXT5":
			return decodeBlocks(body, w, h, 16, decodeDXT5Block)
		case "ATI1", "BC4U":
			return decodeBlocks(body, w, h, 8, decodeBC4Block)
		case "ATI2", "BC5U":
			return decodeBlocks(body, w, h, 16, decodeBC5Block)
		case "DX10":
			if len(body) < 20 {
				return nil, errors.New("short DX10 header")
			}
			dxgi := le.Uint32(body[0:])
			body = body[20:]
			switch dxgi {
			case 71, 72: // BC1
				return decodeBlocks(body, w, h, 8, decodeDXT1Block)
			case 74, 75: // BC2
				return decodeBlocks(body, w, h, 16, decodeDXT3Block)
			case 77, 78: // BC3
				return decodeBlocks(body, w, h, 16, decodeDXT5Block)
			case 80: // BC4
				return decodeBlocks(body, w, h, 8, decodeBC4Block)
			case 83: // BC5
				return decodeBlocks(body, w, h, 16, decodeBC5Block)
			case 28, 29: // R8G8B8A8
				return decodeMasked(body, w, h, 32, 0xff, 0xff00, 0xff0000, 0xff000000)
			case 87, 91: // B8G8R8A8
				return decodeMasked(body, w, h, 32, 0xff0000, 0xff00, 0xff, 0xff000000)
			default:
				return nil, fmt.Errorf("unsupported DXGI format %d", dxgi)
			}
		default:
			return nil, fmt.Errorf("unsupported DDS fourCC %q", fourCC)
		}
	}
	if pfFlags&(ddpfRGB|ddpfLuminance) != 0 {
		if pfFlags&ddpfAlphaPixels == 0 {
			aMask = 0
		}
		if pfFlags&ddpfLuminance != 0 && pfFlags&ddpfRGB == 0 {
			gMask, bMask = rMask, rMask
		}
		return decodeMasked(body, w, h, bpp, rMask, gMask, bMask, aMask)
	}
	return nil, fmt.Errorf("unsupported DDS pixel format flags %#x", pfFlags)
}

func decodeMasked(body []byte, w, h, bpp int, rm, gm, bm, am uint32) (*image.NRGBA, error) {
	bytesPP := bpp / 8
	if bytesPP < 1 || bytesPP > 4 {
		return nil, fmt.Errorf("unsupported bpp %d", bpp)
	}
	if len(body) < w*h*bytesPP {
		return nil, errors.New("DDS data truncated")
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	ext := func(v, m uint32) uint8 {
		if m == 0 {
			return 255
		}
		shift := 0
		for m&1 == 0 {
			m >>= 1
			shift++
		}
		x := (v >> shift) & m
		if m == 255 {
			return uint8(x)
		}
		return uint8(x * 255 / m)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			p := body[(y*w+x)*bytesPP:]
			var v uint32
			for k := 0; k < bytesPP; k++ {
				v |= uint32(p[k]) << (8 * k)
			}
			i := out.PixOffset(x, y)
			out.Pix[i] = ext(v, rm)
			out.Pix[i+1] = ext(v, gm)
			out.Pix[i+2] = ext(v, bm)
			out.Pix[i+3] = ext(v, am)
		}
	}
	return out, nil
}

type blockFunc func(b []byte, out *[16][4]uint8)

func decodeBlocks(body []byte, w, h, blockSize int, f blockFunc) (*image.NRGBA, error) {
	bw, bh := (w+3)/4, (h+3)/4
	if len(body) < bw*bh*blockSize {
		return nil, errors.New("DDS data truncated")
	}
	out := image.NewNRGBA(image.Rect(0, 0, w, h))
	var px [16][4]uint8
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			f(body[(by*bw+bx)*blockSize:], &px)
			for j := 0; j < 4; j++ {
				y := by*4 + j
				if y >= h {
					break
				}
				for i := 0; i < 4; i++ {
					x := bx*4 + i
					if x >= w {
						break
					}
					o := out.PixOffset(x, y)
					c := px[j*4+i]
					out.Pix[o], out.Pix[o+1], out.Pix[o+2], out.Pix[o+3] = c[0], c[1], c[2], c[3]
				}
			}
		}
	}
	return out, nil
}

func rgb565(c uint16) (uint8, uint8, uint8) {
	r := uint8((c >> 11) & 31)
	g := uint8((c >> 5) & 63)
	b := uint8(c & 31)
	return (r << 3) | (r >> 2), (g << 2) | (g >> 4), (b << 3) | (b >> 2)
}

func colorBlock(b []byte, out *[16][4]uint8, allowPunch bool) {
	c0 := binary.LittleEndian.Uint16(b[0:])
	c1 := binary.LittleEndian.Uint16(b[2:])
	var pal [4][4]uint8
	r0, g0, b0 := rgb565(c0)
	r1, g1, b1 := rgb565(c1)
	pal[0] = [4]uint8{r0, g0, b0, 255}
	pal[1] = [4]uint8{r1, g1, b1, 255}
	if c0 > c1 || !allowPunch {
		pal[2] = [4]uint8{uint8((2*int(r0) + int(r1) + 1) / 3), uint8((2*int(g0) + int(g1) + 1) / 3), uint8((2*int(b0) + int(b1) + 1) / 3), 255}
		pal[3] = [4]uint8{uint8((int(r0) + 2*int(r1) + 1) / 3), uint8((int(g0) + 2*int(g1) + 1) / 3), uint8((int(b0) + 2*int(b1) + 1) / 3), 255}
	} else {
		pal[2] = [4]uint8{uint8((int(r0) + int(r1)) / 2), uint8((int(g0) + int(g1)) / 2), uint8((int(b0) + int(b1)) / 2), 255}
		pal[3] = [4]uint8{0, 0, 0, 0}
	}
	bits := binary.LittleEndian.Uint32(b[4:])
	for i := 0; i < 16; i++ {
		out[i] = pal[(bits>>(2*i))&3]
	}
}

func decodeDXT1Block(b []byte, out *[16][4]uint8) { colorBlock(b, out, true) }

func decodeDXT3Block(b []byte, out *[16][4]uint8) {
	colorBlock(b[8:], out, false)
	for i := 0; i < 16; i++ {
		a := (b[i/2] >> (4 * (i % 2))) & 0xf
		out[i][3] = a | a<<4
	}
}

func alphaBlock(b []byte) [16]uint8 {
	a0, a1 := b[0], b[1]
	var pal [8]uint8
	pal[0], pal[1] = a0, a1
	if a0 > a1 {
		for i := 1; i < 7; i++ {
			pal[i+1] = uint8(((7-i)*int(a0) + i*int(a1) + 3) / 7)
		}
	} else {
		for i := 1; i < 5; i++ {
			pal[i+1] = uint8(((5-i)*int(a0) + i*int(a1) + 2) / 5)
		}
		pal[6], pal[7] = 0, 255
	}
	var bits uint64
	for i := 0; i < 6; i++ {
		bits |= uint64(b[2+i]) << (8 * i)
	}
	var out [16]uint8
	for i := 0; i < 16; i++ {
		out[i] = pal[(bits>>(3*i))&7]
	}
	return out
}

func decodeDXT5Block(b []byte, out *[16][4]uint8) {
	colorBlock(b[8:], out, false)
	a := alphaBlock(b)
	for i := 0; i < 16; i++ {
		out[i][3] = a[i]
	}
}

func decodeBC4Block(b []byte, out *[16][4]uint8) {
	r := alphaBlock(b)
	for i := 0; i < 16; i++ {
		out[i] = [4]uint8{r[i], r[i], r[i], 255}
	}
}

func decodeBC5Block(b []byte, out *[16][4]uint8) {
	r := alphaBlock(b)
	g := alphaBlock(b[8:])
	for i := 0; i < 16; i++ {
		out[i] = [4]uint8{r[i], g[i], 255, 255}
	}
}

// DecodeDXT1 decodes raw DXT1 data of given size (used by SMT tiles and
// SMF minimaps).
func DecodeDXT1(body []byte, w, h int) (*image.NRGBA, error) {
	return decodeBlocks(body, w, h, 8, decodeDXT1Block)
}

// DecodeDXT1Into decodes a DXT1 tile directly into dst at (ox, oy).
func DecodeDXT1Into(body []byte, w, h int, dst *image.NRGBA, ox, oy int) {
	bw, bh := (w+3)/4, (h+3)/4
	var px [16][4]uint8
	for by := 0; by < bh; by++ {
		for bx := 0; bx < bw; bx++ {
			off := (by*bw + bx) * 8
			if off+8 > len(body) {
				return
			}
			colorBlock(body[off:], &px, true)
			for j := 0; j < 4; j++ {
				for i := 0; i < 4; i++ {
					x, y := ox+bx*4+i, oy+by*4+j
					o := dst.PixOffset(x, y)
					c := px[j*4+i]
					dst.Pix[o], dst.Pix[o+1], dst.Pix[o+2], dst.Pix[o+3] = c[0], c[1], c[2], 255
				}
			}
		}
	}
}

var _ = color.NRGBA{}
