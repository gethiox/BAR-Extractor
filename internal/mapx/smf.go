// Package mapx reads Spring/Recoil SMF maps (heightmap, SMT tile texture,
// metal map, features, mapinfo) for export to Blender.
package mapx

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"

	"github.com/gethiox/BAR-Extractor/internal/img"
)

type SMF struct {
	MapX, MapY   int // squares
	SquareSize   int
	TexelsPerSq  int
	TileSize     int
	MinH, MaxH   float64
	RawHeights   []uint16 // (MapX+1)*(MapY+1)
	TypeMap      []byte   // MapX/2 * MapY/2
	MetalMap     []byte   // MapX/2 * MapY/2
	GrassMap     []byte   // MapX/4 * MapY/4 (optional)
	TileFiles    []string
	TileCounts   []int
	TileIndex    []int32 // MapX/4 * MapY/4
	Minimap      []byte  // DXT1 1024x1024 + mips
	FeatureTypes []string
	Features     []SMFFeature
}

type SMFFeature struct {
	Type     int
	X, Y, Z  float64
	Rotation float64 // heading units (-32768..32767 = full circle)
	Size     float64
}

func ParseSMF(d []byte) (*SMF, error) {
	if len(d) < 80 || !bytes.HasPrefix(d, []byte("spring map file")) {
		return nil, errors.New("not an SMF file")
	}
	le := binary.LittleEndian
	i32 := func(o int) int { return int(int32(le.Uint32(d[o:]))) }
	f32 := func(o int) float64 { return float64(math.Float32frombits(le.Uint32(d[o:]))) }
	s := &SMF{
		MapX: i32(24), MapY: i32(28), SquareSize: i32(32), TexelsPerSq: i32(36), TileSize: i32(40),
		MinH: f32(44), MaxH: f32(48),
	}
	heightPtr, typePtr, tilesPtr := i32(52), i32(56), i32(60)
	miniPtr, metalPtr, featPtr := i32(64), i32(68), i32(72)
	numExtra := i32(76)
	if s.MapX <= 0 || s.MapY <= 0 || s.MapX > 32768 || s.MapY > 32768 {
		return nil, fmt.Errorf("bad map size %dx%d", s.MapX, s.MapY)
	}
	check := func(off, n int) error {
		if off < 0 || off+n > len(d) {
			return fmt.Errorf("smf section out of range (%d+%d > %d)", off, n, len(d))
		}
		return nil
	}
	nh := (s.MapX + 1) * (s.MapY + 1)
	if err := check(heightPtr, nh*2); err != nil {
		return nil, err
	}
	s.RawHeights = make([]uint16, nh)
	for i := range s.RawHeights {
		s.RawHeights[i] = le.Uint16(d[heightPtr+2*i:])
	}
	half := (s.MapX / 2) * (s.MapY / 2)
	if check(typePtr, half) == nil {
		s.TypeMap = append([]byte(nil), d[typePtr:typePtr+half]...)
	}
	if check(metalPtr, half) == nil {
		s.MetalMap = append([]byte(nil), d[metalPtr:metalPtr+half]...)
	}
	if check(miniPtr, 699048) == nil {
		s.Minimap = d[miniPtr : miniPtr+699048]
	}
	// extra headers (grass)
	off := 80
	for i := 0; i < numExtra && off+8 <= len(d); i++ {
		size, typ := i32(off), i32(off+4)
		if typ == 1 && off+12 <= len(d) {
			gp := i32(off + 8)
			q := (s.MapX / 4) * (s.MapY / 4)
			if check(gp, q) == nil {
				s.GrassMap = append([]byte(nil), d[gp:gp+q]...)
			}
		}
		if size <= 0 {
			break
		}
		off += size
	}
	// tiles
	if err := check(tilesPtr, 8); err != nil {
		return nil, err
	}
	nFiles := i32(tilesPtr)
	p := tilesPtr + 8
	for i := 0; i < nFiles; i++ {
		if p+4 > len(d) {
			return nil, errors.New("truncated tile header")
		}
		cnt := i32(p)
		p += 4
		e := bytes.IndexByte(d[p:], 0)
		if e < 0 {
			return nil, errors.New("truncated tile file name")
		}
		s.TileFiles = append(s.TileFiles, string(d[p:p+e]))
		s.TileCounts = append(s.TileCounts, cnt)
		p += e + 1
	}
	nt := (s.MapX * s.TexelsPerSq / s.TileSize) * (s.MapY * s.TexelsPerSq / s.TileSize)
	if err := check(p, nt*4); err != nil {
		return nil, err
	}
	s.TileIndex = make([]int32, nt)
	for i := range s.TileIndex {
		s.TileIndex[i] = int32(le.Uint32(d[p+4*i:]))
	}
	// features
	if featPtr > 0 && check(featPtr, 8) == nil {
		nTypes, nFeat := i32(featPtr), i32(featPtr+4)
		q := featPtr + 8
		for i := 0; i < nTypes && q < len(d); i++ {
			e := bytes.IndexByte(d[q:], 0)
			if e < 0 {
				break
			}
			s.FeatureTypes = append(s.FeatureTypes, string(d[q:q+e]))
			q += e + 1
		}
		for i := 0; i < nFeat && q+24 <= len(d); i++ {
			s.Features = append(s.Features, SMFFeature{
				Type: i32(q), X: f32(q + 4), Y: f32(q + 8), Z: f32(q + 12), Rotation: f32(q + 16), Size: f32(q + 20),
			})
			q += 24
		}
	}
	return s, nil
}

// Height returns the world height at heightmap vertex (x, z).
func (s *SMF) Height(x, z int) float64 {
	x = max(0, min(s.MapX, x))
	z = max(0, min(s.MapY, z))
	raw := s.RawHeights[z*(s.MapX+1)+x]
	return s.MinH + float64(raw)*(s.MaxH-s.MinH)/65536.0
}

// HeightAt samples the terrain bilinearly at world position (elmos).
func (s *SMF) HeightAt(wx, wz float64) float64 {
	fx := wx / float64(s.SquareSize)
	fz := wz / float64(s.SquareSize)
	x0, z0 := int(math.Floor(fx)), int(math.Floor(fz))
	tx, tz := fx-float64(x0), fz-float64(z0)
	h00, h10 := s.Height(x0, z0), s.Height(x0+1, z0)
	h01, h11 := s.Height(x0, z0+1), s.Height(x0+1, z0+1)
	// engine triangulation: split along the diagonal like CGround
	if tx+tz <= 1 {
		return h00 + (h10-h00)*tx + (h01-h00)*tz
	}
	return h11 + (h01-h11)*(1-tx) + (h10-h11)*(1-tz)
}

// MinimapImage decodes the 1024x1024 DXT1 minimap.
func (s *SMF) MinimapImage() (*image.NRGBA, error) {
	if len(s.Minimap) < 1024*1024/2 {
		return nil, errors.New("no minimap")
	}
	return img.DecodeDXT1(s.Minimap[:1024*1024/2], 1024, 1024)
}

// ---------------------------------------------------------------- SMT

// AssembleTexture builds the full map diffuse texture from the SMT tile
// files. level selects the tile mip (0 = 32 texels per tile = 1 texel per
// elmo, 1 = 16, 2 = 8, 3 = 4).
func (s *SMF) AssembleTexture(smts [][]byte, level int) (*image.NRGBA, error) {
	if level < 0 || level > 3 {
		level = 0
	}
	tilePx := 32 >> level
	mipOff := []int{0, 512, 640, 672}[level]
	mipSize := tilePx * tilePx / 2
	type tileRef struct {
		data []byte
		off  int
	}
	var tiles []tileRef
	for fi, data := range smts {
		if len(data) < 32 || !bytes.HasPrefix(data, []byte("spring tilefile")) {
			return nil, fmt.Errorf("tile file %d: bad header", fi)
		}
		n := int(int32(binary.LittleEndian.Uint32(data[20:])))
		if fi < len(s.TileCounts) && s.TileCounts[fi] < n {
			n = s.TileCounts[fi]
		}
		for t := 0; t < n; t++ {
			o := 32 + t*680
			if o+680 > len(data) {
				break
			}
			tiles = append(tiles, tileRef{data, o})
		}
	}
	tw := s.MapX * s.TexelsPerSq / s.TileSize
	th := s.MapY * s.TexelsPerSq / s.TileSize
	out := image.NewNRGBA(image.Rect(0, 0, tw*tilePx, th*tilePx))
	for ty := 0; ty < th; ty++ {
		for tx := 0; tx < tw; tx++ {
			idx := int(s.TileIndex[ty*tw+tx])
			if idx < 0 || idx >= len(tiles) {
				continue
			}
			t := tiles[idx]
			img.DecodeDXT1Into(t.data[t.off+mipOff:t.off+mipOff+mipSize], tilePx, tilePx, out, tx*tilePx, ty*tilePx)
		}
	}
	return out, nil
}
