package vfs

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"
)

// ---------------------------------------------------------------- zip

type Zip struct {
	path  string
	mu    sync.Mutex
	r     *zip.ReadCloser
	files map[string]*zip.File
}

func NewZip(p string) (*Zip, error) {
	r, err := zip.OpenReader(p)
	if err != nil {
		return nil, err
	}
	z := &Zip{path: p, r: r, files: map[string]*zip.File{}}
	for _, f := range r.File {
		if f.FileInfo().IsDir() {
			continue
		}
		z.files[Normalize(f.Name)] = f
	}
	return z, nil
}

func (z *Zip) Name() string { return z.path }

func (z *Zip) Files() []string {
	out := make([]string, 0, len(z.files))
	for k := range z.files {
		out = append(out, k)
	}
	return out
}

func (z *Zip) Read(n string) ([]byte, error) {
	z.mu.Lock()
	defer z.mu.Unlock()
	f, ok := z.files[n]
	if !ok {
		return nil, os.ErrNotExist
	}
	rc, err := f.Open()
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

// ---------------------------------------------------------------- rapid

// Rapid reads a rapid package (.sdp) whose files live in a sibling
// pool/ directory as gzip-compressed blobs named after their md5.
type Rapid struct {
	sdp   string
	pool  string
	files map[string]string // norm -> pool file path
}

func NewRapid(sdp string) (*Rapid, error) {
	raw, err := os.ReadFile(sdp)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("rapid %s: %w", sdp, err)
	}
	idx, err := io.ReadAll(gz)
	if err != nil {
		return nil, err
	}
	pool := filepath.Join(filepath.Dir(filepath.Dir(sdp)), "pool")
	r := &Rapid{sdp: sdp, pool: pool, files: map[string]string{}}
	for p := 0; p < len(idx); {
		nl := int(idx[p])
		p++
		if p+nl+24 > len(idx) {
			break
		}
		name := string(idx[p : p+nl])
		p += nl
		md5 := hex.EncodeToString(idx[p : p+16])
		p += 16
		_ = binary.BigEndian.Uint32(idx[p:]) // crc32
		p += 4
		_ = binary.BigEndian.Uint32(idx[p:]) // size
		p += 4
		r.files[Normalize(name)] = filepath.Join(pool, md5[:2], md5[2:]+".gz")
	}
	return r, nil
}

func (r *Rapid) Name() string { return r.sdp }

func (r *Rapid) Files() []string {
	out := make([]string, 0, len(r.files))
	for k := range r.files {
		out = append(out, k)
	}
	return out
}

func (r *Rapid) Read(n string) ([]byte, error) {
	p, ok := r.files[n]
	if !ok {
		return nil, os.ErrNotExist
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	return io.ReadAll(gz)
}
