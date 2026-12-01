package vfs

// Minimal 7z archive reader sufficient for Spring .sd7 content:
// LZMA, LZMA2, Deflate, BZip2 and Copy coders, solid or non-solid
// archives, optionally with an encoded (compressed) header.

import (
	"bytes"
	"compress/bzip2"
	"compress/flate"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode/utf16"

	"github.com/ulikunitz/xz/lzma"
)

const (
	k7End                   = 0x00
	k7Header                = 0x01
	k7ArchiveProperties     = 0x02
	k7AdditionalStreamsInfo = 0x03
	k7MainStreamsInfo       = 0x04
	k7FilesInfo             = 0x05
	k7PackInfo              = 0x06
	k7UnPackInfo            = 0x07
	k7SubStreamsInfo        = 0x08
	k7Size                  = 0x09
	k7CRC                   = 0x0A
	k7Folder                = 0x0B
	k7CodersUnPackSize      = 0x0C
	k7NumUnPackStream       = 0x0D
	k7EmptyStream           = 0x0E
	k7EmptyFile             = 0x0F
	k7Name                  = 0x11
	k7EncodedHeader         = 0x17
	k7Dummy                 = 0x19
)

type szCoder struct {
	id       []byte
	numIn    int
	numOut   int
	props    []byte
	firstIn  int
	firstOut int
}

type szBindPair struct{ in, out int }

type szFolder struct {
	coders        []szCoder
	bindPairs     []szBindPair
	packedStreams []int // in-stream indices fed by pack streams
	unpackSizes   []uint64
	firstPack     int
	numSubStreams int
	subSizes      []uint64
	hasCRC        bool
}

type szFile struct {
	name    string
	folder  int
	offset  uint64 // inside folder output
	size    uint64
	isDir   bool
	hasData bool
}

type SevenZip struct {
	path      string
	f         *os.File
	packPos   uint64
	packSizes []uint64
	folders   []*szFolder
	files     map[string]*szFile

	mu    sync.Mutex
	cache map[int][]byte
}

type szReader struct {
	b []byte
	p int
}

func (r *szReader) byte() (byte, error) {
	if r.p >= len(r.b) {
		return 0, io.ErrUnexpectedEOF
	}
	c := r.b[r.p]
	r.p++
	return c, nil
}

func (r *szReader) bytes(n int) ([]byte, error) {
	if n < 0 || r.p+n > len(r.b) {
		return nil, io.ErrUnexpectedEOF
	}
	o := r.b[r.p : r.p+n]
	r.p += n
	return o, nil
}

func (r *szReader) number() (uint64, error) {
	first, err := r.byte()
	if err != nil {
		return 0, err
	}
	mask := byte(0x80)
	var v uint64
	for i := 0; i < 8; i++ {
		if first&mask == 0 {
			high := uint64(first & (mask - 1))
			v |= high << (8 * uint(i))
			return v, nil
		}
		b, err := r.byte()
		if err != nil {
			return 0, err
		}
		v |= uint64(b) << (8 * uint(i))
		mask >>= 1
	}
	return v, nil
}

func (r *szReader) num() (int, error) {
	v, err := r.number()
	if v > 1<<31 {
		return 0, errors.New("7z: number too large")
	}
	return int(v), err
}

func (r *szReader) bitVector(n int) ([]bool, error) {
	out := make([]bool, n)
	var b byte
	var mask byte
	for i := 0; i < n; i++ {
		if mask == 0 {
			var err error
			b, err = r.byte()
			if err != nil {
				return nil, err
			}
			mask = 0x80
		}
		out[i] = b&mask != 0
		mask >>= 1
	}
	return out, nil
}

func (r *szReader) digests(n int) ([]bool, error) {
	all, err := r.byte()
	if err != nil {
		return nil, err
	}
	defined := make([]bool, n)
	if all != 0 {
		for i := range defined {
			defined[i] = true
		}
	} else if defined, err = r.bitVector(n); err != nil {
		return nil, err
	}
	for _, d := range defined {
		if d {
			if _, err := r.bytes(4); err != nil {
				return nil, err
			}
		}
	}
	return defined, nil
}

func NewSevenZip(p string) (*SevenZip, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	z := &SevenZip{path: p, f: f, files: map[string]*szFile{}, cache: map[int][]byte{}}
	if err := z.init(); err != nil {
		f.Close()
		return nil, fmt.Errorf("7z %s: %w", p, err)
	}
	return z, nil
}

func (z *SevenZip) init() error {
	var sig [32]byte
	if _, err := io.ReadFull(z.f, sig[:]); err != nil {
		return err
	}
	if !bytes.Equal(sig[:6], []byte{'7', 'z', 0xBC, 0xAF, 0x27, 0x1C}) {
		return errors.New("bad signature")
	}
	nextOff := binary.LittleEndian.Uint64(sig[12:])
	nextSize := binary.LittleEndian.Uint64(sig[20:])
	if nextSize == 0 {
		return nil
	}
	hdr := make([]byte, nextSize)
	if _, err := z.f.ReadAt(hdr, int64(32+nextOff)); err != nil {
		return err
	}
	for {
		r := &szReader{b: hdr}
		id, err := r.byte()
		if err != nil {
			return err
		}
		switch id {
		case k7Header:
			return z.readHeader(r)
		case k7EncodedHeader:
			// streams info describing how to decode the real header
			tmp := &SevenZip{path: z.path, f: z.f, cache: map[int][]byte{}}
			if err := tmp.readStreamsInfo(r); err != nil {
				return err
			}
			if len(tmp.folders) == 0 {
				return errors.New("encoded header without folders")
			}
			hdr, err = tmp.decodeFolder(0)
			if err != nil {
				return fmt.Errorf("decode header: %w", err)
			}
		default:
			return fmt.Errorf("unexpected header id %#x", id)
		}
	}
}

func (z *SevenZip) readHeader(r *szReader) error {
	for {
		id, err := r.byte()
		if err != nil {
			return err
		}
		switch id {
		case k7End:
			return nil
		case k7ArchiveProperties:
			for {
				t, err := r.byte()
				if err != nil {
					return err
				}
				if t == 0 {
					break
				}
				n, err := r.num()
				if err != nil {
					return err
				}
				if _, err := r.bytes(n); err != nil {
					return err
				}
			}
		case k7AdditionalStreamsInfo:
			tmp := &SevenZip{}
			if err := tmp.readStreamsInfo(r); err != nil {
				return err
			}
		case k7MainStreamsInfo:
			if err := z.readStreamsInfo(r); err != nil {
				return err
			}
		case k7FilesInfo:
			if err := z.readFilesInfo(r); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected property %#x in header", id)
		}
	}
}

func (z *SevenZip) readStreamsInfo(r *szReader) error {
	for {
		id, err := r.byte()
		if err != nil {
			return err
		}
		switch id {
		case k7End:
			return nil
		case k7PackInfo:
			if err := z.readPackInfo(r); err != nil {
				return err
			}
		case k7UnPackInfo:
			if err := z.readUnpackInfo(r); err != nil {
				return err
			}
		case k7SubStreamsInfo:
			if err := z.readSubStreams(r); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected property %#x in streams info", id)
		}
	}
}

func (z *SevenZip) readPackInfo(r *szReader) error {
	var err error
	if z.packPos, err = r.number(); err != nil {
		return err
	}
	n, err := r.num()
	if err != nil {
		return err
	}
	z.packSizes = make([]uint64, n)
	for {
		id, err := r.byte()
		if err != nil {
			return err
		}
		switch id {
		case k7End:
			return nil
		case k7Size:
			for i := range z.packSizes {
				if z.packSizes[i], err = r.number(); err != nil {
					return err
				}
			}
		case k7CRC:
			if _, err := r.digests(n); err != nil {
				return err
			}
		default:
			return fmt.Errorf("unexpected property %#x in pack info", id)
		}
	}
}

func (z *SevenZip) readUnpackInfo(r *szReader) error {
	id, err := r.byte()
	if err != nil || id != k7Folder {
		return fmt.Errorf("expected folder, got %#x", id)
	}
	n, err := r.num()
	if err != nil {
		return err
	}
	if ext, _ := r.byte(); ext != 0 {
		return errors.New("external folders unsupported")
	}
	packIdx := 0
	z.folders = make([]*szFolder, n)
	for i := range z.folders {
		fo := &szFolder{numSubStreams: 1}
		nc, err := r.num()
		if err != nil {
			return err
		}
		totalIn, totalOut := 0, 0
		for c := 0; c < nc; c++ {
			flag, err := r.byte()
			if err != nil {
				return err
			}
			cd := szCoder{numIn: 1, numOut: 1}
			if cd.id, err = r.bytes(int(flag & 0x0f)); err != nil {
				return err
			}
			if flag&0x10 != 0 {
				if cd.numIn, err = r.num(); err != nil {
					return err
				}
				if cd.numOut, err = r.num(); err != nil {
					return err
				}
			}
			if flag&0x20 != 0 {
				ps, err := r.num()
				if err != nil {
					return err
				}
				if cd.props, err = r.bytes(ps); err != nil {
					return err
				}
			}
			if flag&0x80 != 0 {
				return errors.New("alternative coder methods unsupported")
			}
			cd.firstIn, cd.firstOut = totalIn, totalOut
			totalIn += cd.numIn
			totalOut += cd.numOut
			fo.coders = append(fo.coders, cd)
		}
		for b := 0; b < totalOut-1; b++ {
			in, err := r.num()
			if err != nil {
				return err
			}
			out, err := r.num()
			if err != nil {
				return err
			}
			fo.bindPairs = append(fo.bindPairs, szBindPair{in, out})
		}
		numPacked := totalIn - (totalOut - 1)
		if numPacked == 1 {
			for k := 0; k < totalIn; k++ {
				bound := false
				for _, bp := range fo.bindPairs {
					if bp.in == k {
						bound = true
					}
				}
				if !bound {
					fo.packedStreams = []int{k}
					break
				}
			}
		} else {
			for k := 0; k < numPacked; k++ {
				v, err := r.num()
				if err != nil {
					return err
				}
				fo.packedStreams = append(fo.packedStreams, v)
			}
		}
		fo.firstPack = packIdx
		packIdx += numPacked
		fo.unpackSizes = make([]uint64, totalOut)
		z.folders[i] = fo
	}
	if id, _ := r.byte(); id != k7CodersUnPackSize {
		return errors.New("expected coders unpack size")
	}
	for _, fo := range z.folders {
		for k := range fo.unpackSizes {
			if fo.unpackSizes[k], err = r.number(); err != nil {
				return err
			}
		}
	}
	for {
		id, err := r.byte()
		if err != nil {
			return err
		}
		switch id {
		case k7End:
			return nil
		case k7CRC:
			def, err := r.digests(len(z.folders))
			if err != nil {
				return err
			}
			for i, d := range def {
				z.folders[i].hasCRC = d
			}
		default:
			return fmt.Errorf("unexpected property %#x in unpack info", id)
		}
	}
}

func (fo *szFolder) mainOut() int {
	for k := range fo.unpackSizes {
		bound := false
		for _, bp := range fo.bindPairs {
			if bp.out == k {
				bound = true
			}
		}
		if !bound {
			return k
		}
	}
	return 0
}

func (fo *szFolder) size() uint64 { return fo.unpackSizes[fo.mainOut()] }

func (z *SevenZip) readSubStreams(r *szReader) error {
	id, err := r.byte()
	if err != nil {
		return err
	}
	if id == k7NumUnPackStream {
		for _, fo := range z.folders {
			if fo.numSubStreams, err = r.num(); err != nil {
				return err
			}
		}
		if id, err = r.byte(); err != nil {
			return err
		}
	}
	hasSizes := id == k7Size
	for _, fo := range z.folders {
		if fo.numSubStreams == 0 {
			continue
		}
		var sum uint64
		fo.subSizes = nil
		for k := 0; k < fo.numSubStreams-1; k++ {
			var s uint64
			if hasSizes {
				if s, err = r.number(); err != nil {
					return err
				}
			}
			fo.subSizes = append(fo.subSizes, s)
			sum += s
		}
		fo.subSizes = append(fo.subSizes, fo.size()-sum)
	}
	if hasSizes {
		if id, err = r.byte(); err != nil {
			return err
		}
	}
	for id != k7End {
		if id == k7CRC {
			n := 0
			for _, fo := range z.folders {
				if fo.numSubStreams == 1 && fo.hasCRC {
					continue
				}
				n += fo.numSubStreams
			}
			if _, err := r.digests(n); err != nil {
				return err
			}
		} else {
			return fmt.Errorf("unexpected property %#x in substreams", id)
		}
		if id, err = r.byte(); err != nil {
			return err
		}
	}
	return nil
}

func (z *SevenZip) readFilesInfo(r *szReader) error {
	n, err := r.num()
	if err != nil {
		return err
	}
	files := make([]szFile, n)
	var emptyStream, emptyFile []bool
	for {
		t, err := r.byte()
		if err != nil {
			return err
		}
		if t == k7End {
			break
		}
		size, err := r.num()
		if err != nil {
			return err
		}
		data, err := r.bytes(size)
		if err != nil {
			return err
		}
		pr := &szReader{b: data}
		switch t {
		case k7EmptyStream:
			if emptyStream, err = pr.bitVector(n); err != nil {
				return err
			}
		case k7EmptyFile:
			cnt := 0
			for _, e := range emptyStream {
				if e {
					cnt++
				}
			}
			if emptyFile, err = pr.bitVector(cnt); err != nil {
				return err
			}
		case k7Name:
			if ext, _ := pr.byte(); ext != 0 {
				return errors.New("external names unsupported")
			}
			rest := data[1:]
			idx := 0
			var cur []uint16
			for i := 0; i+1 < len(rest) && idx < n; i += 2 {
				c := binary.LittleEndian.Uint16(rest[i:])
				if c == 0 {
					files[idx].name = string(utf16.Decode(cur))
					cur = cur[:0]
					idx++
					continue
				}
				cur = append(cur, c)
			}
		}
	}
	emptyIdx := 0
	folder, sub := 0, 0
	var offset uint64
	for i := range files {
		f := &files[i]
		isEmpty := len(emptyStream) > 0 && emptyStream[i]
		if isEmpty {
			isFile := len(emptyFile) > emptyIdx && emptyFile[emptyIdx]
			emptyIdx++
			f.isDir = !isFile
			continue
		}
		for folder < len(z.folders) && sub >= z.folders[folder].numSubStreams {
			folder++
			sub = 0
			offset = 0
		}
		if folder >= len(z.folders) {
			return errors.New("more files than streams")
		}
		fo := z.folders[folder]
		if fo.subSizes == nil {
			fo.subSizes = []uint64{fo.size()}
		}
		f.folder = folder
		f.offset = offset
		f.size = fo.subSizes[sub]
		f.hasData = true
		offset += f.size
		sub++
	}
	for i := range files {
		f := files[i]
		if f.isDir || f.name == "" {
			continue
		}
		z.files[Normalize(f.name)] = &f
	}
	return nil
}

// decodeFolder fully decompresses one folder.
func (z *SevenZip) decodeFolder(idx int) ([]byte, error) {
	fo := z.folders[idx]
	// offset of the folder's first pack stream
	pos := 32 + z.packPos
	for i := 0; i < fo.firstPack; i++ {
		pos += z.packSizes[i]
	}
	packStart := make([]uint64, len(fo.packedStreams))
	p := pos
	for i := range fo.packedStreams {
		packStart[i] = p
		p += z.packSizes[fo.firstPack+i]
	}
	var outReader func(out int) (io.Reader, error)
	inReader := func(in int) (io.Reader, error) {
		for _, bp := range fo.bindPairs {
			if bp.in == in {
				return outReader(bp.out)
			}
		}
		for k, ps := range fo.packedStreams {
			if ps == in {
				sz := z.packSizes[fo.firstPack+k]
				return io.NewSectionReader(z.f, int64(packStart[k]), int64(sz)), nil
			}
		}
		return nil, fmt.Errorf("unbound input stream %d", in)
	}
	outReader = func(out int) (io.Reader, error) {
		for _, c := range fo.coders {
			if out < c.firstOut || out >= c.firstOut+c.numOut {
				continue
			}
			if fmt.Sprintf("%x", c.id) == "0303011b" && c.numIn == 4 && c.numOut == 1 {
				var bufs [4][]byte
				for k := 0; k < 4; k++ {
					in, err := inReader(c.firstIn + k)
					if err != nil {
						return nil, err
					}
					if bufs[k], err = io.ReadAll(in); err != nil {
						return nil, fmt.Errorf("bcj2 input %d: %w", k, err)
					}
				}
				data, err := bcj2Decode(bufs[0], bufs[1], bufs[2], bufs[3], int(fo.unpackSizes[out]))
				if err != nil {
					return nil, err
				}
				return bytes.NewReader(data), nil
			}
			if c.numIn != 1 || c.numOut != 1 {
				return nil, fmt.Errorf("complex coder %x unsupported", c.id)
			}
			in, err := inReader(c.firstIn)
			if err != nil {
				return nil, err
			}
			return newCoderReader(c, in, fo.unpackSizes[out])
		}
		return nil, fmt.Errorf("no coder for output %d", out)
	}
	r, err := outReader(fo.mainOut())
	if err != nil {
		return nil, err
	}
	buf := make([]byte, fo.size())
	if _, err := io.ReadFull(r, buf); err != nil {
		return nil, fmt.Errorf("decompress: %w", err)
	}
	return buf, nil
}

func newCoderReader(c szCoder, in io.Reader, size uint64) (io.Reader, error) {
	id := fmt.Sprintf("%x", c.id)
	switch id {
	case "00": // copy
		return in, nil
	case "030101": // LZMA
		if len(c.props) < 5 {
			return nil, errors.New("bad LZMA props")
		}
		hdr := make([]byte, 13)
		copy(hdr, c.props[:5])
		binary.LittleEndian.PutUint64(hdr[5:], size)
		return lzma.NewReader(io.MultiReader(bytes.NewReader(hdr), in))
	case "21": // LZMA2
		if len(c.props) < 1 {
			return nil, errors.New("bad LZMA2 props")
		}
		pb := c.props[0]
		dict := uint64(0xFFFFFFFF)
		if pb < 40 {
			dict = uint64(2|(pb&1)) << (pb/2 + 11)
		}
		if dict > 1<<31 {
			dict = 1 << 31
		}
		if dict < 4096 {
			dict = 4096
		}
		return lzma.Reader2Config{DictCap: int(dict)}.NewReader2(in)
	case "03": // delta filter
		dist := 1
		if len(c.props) > 0 {
			dist = int(c.props[0]) + 1
		}
		data, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		for i := dist; i < len(data); i++ {
			data[i] += data[i-dist]
		}
		return bytes.NewReader(data), nil
	case "03030103": // x86 BCJ
		data, err := io.ReadAll(in)
		if err != nil {
			return nil, err
		}
		return bytes.NewReader(bcjX86Decode(data)), nil
	case "040108": // deflate
		return flate.NewReader(in), nil
	case "040202": // bzip2
		return bzip2.NewReader(in), nil
	}
	return nil, fmt.Errorf("unsupported 7z coder %s", id)
}

func (z *SevenZip) Name() string { return z.path }

func (z *SevenZip) Files() []string {
	out := make([]string, 0, len(z.files))
	for k := range z.files {
		out = append(out, k)
	}
	return out
}

func (z *SevenZip) Read(n string) ([]byte, error) {
	f, ok := z.files[n]
	if !ok {
		return nil, os.ErrNotExist
	}
	if !f.hasData {
		return []byte{}, nil
	}
	z.mu.Lock()
	defer z.mu.Unlock()
	data, ok := z.cache[f.folder]
	if !ok {
		var err error
		data, err = z.decodeFolder(f.folder)
		if err != nil {
			return nil, err
		}
		z.cache[f.folder] = data
	}
	out := make([]byte, f.size)
	copy(out, data[f.offset:f.offset+f.size])
	return out, nil
}

// Release drops cached decompressed folders.
func (z *SevenZip) Release() {
	z.mu.Lock()
	z.cache = map[int][]byte{}
	z.mu.Unlock()
}

// Extract writes every file of the archive below dir, keeping the original
// (case sensitive) names.
func (z *SevenZip) Extract(dir string) error {
	seen := map[*szFile]bool{}
	for _, f := range z.files {
		if seen[f] {
			continue
		}
		seen[f] = true
		data, err := z.Read(Normalize(f.name))
		if err != nil {
			return fmt.Errorf("%s: %w", f.name, err)
		}
		p := filepath.Join(dir, filepath.FromSlash(strings.ReplaceAll(f.name, "\\", "/")))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			return err
		}
	}
	return nil
}
