// Package vfs implements a case-insensitive, layered virtual file system
// modelled after the Spring/Recoil VFS: plain directories (.sdd or a git
// checkout), zip archives (.sdz), 7z archives (.sd7) and rapid packages
// (.sdp + pool/).
package vfs

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
)

// Source is a single archive or directory.
type Source interface {
	// Files returns normalized (lower-case, forward slash) paths.
	Files() []string
	// Read returns file contents for a normalized path.
	Read(norm string) ([]byte, error)
	Name() string
}

// FS layers several sources; earlier sources win.
type FS struct {
	mu      sync.Mutex
	sources []Source
	index   map[string]Source
	orig    map[string]string
}

func New() *FS { return &FS{index: map[string]Source{}, orig: map[string]string{}} }

func Normalize(p string) string {
	p = strings.ReplaceAll(p, "\\", "/")
	p = path.Clean("/" + p)
	return strings.ToLower(strings.TrimPrefix(p, "/"))
}

// Add appends a source (lower priority than previously added ones).
func (f *FS) Add(s Source) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sources = append(f.sources, s)
	for _, p := range s.Files() {
		if _, ok := f.index[p]; !ok {
			f.index[p] = s
		}
	}
}

// Mount opens a path as directory, archive or rapid package and adds it.
func (f *FS) Mount(p string) error {
	s, err := Open(p)
	if err != nil {
		return err
	}
	f.Add(s)
	return nil
}

// Open detects the kind of source at path p.
func Open(p string) (Source, error) {
	st, err := os.Stat(p)
	if err != nil {
		return nil, err
	}
	if st.IsDir() {
		return NewDir(p)
	}
	switch strings.ToLower(filepath.Ext(p)) {
	case ".sdz", ".zip":
		return NewZip(p)
	case ".sd7", ".7z":
		return NewSevenZip(p)
	case ".sdp":
		return NewRapid(p)
	}
	return nil, fmt.Errorf("unsupported archive type: %s", p)
}

func (f *FS) Exists(p string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	_, ok := f.index[Normalize(p)]
	return ok
}

func (f *FS) Read(p string) ([]byte, error) {
	n := Normalize(p)
	f.mu.Lock()
	s, ok := f.index[n]
	f.mu.Unlock()
	if !ok {
		return nil, fmt.Errorf("vfs: file not found: %s", p)
	}
	return s.Read(n)
}

// List returns all files below dir (normalized) matching the extension
// (e.g. ".lua"); ext may be empty.
func (f *FS) List(dir, ext string) []string {
	dir = Normalize(dir)
	if dir != "" && dir != "." {
		dir += "/"
	} else {
		dir = ""
	}
	ext = strings.ToLower(ext)
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for p := range f.index {
		if strings.HasPrefix(p, dir) && (ext == "" || strings.HasSuffix(p, ext)) {
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// FindFirst returns the first existing path from candidates.
func (f *FS) FindFirst(cands ...string) (string, bool) {
	for _, c := range cands {
		if c == "" {
			continue
		}
		if f.Exists(c) {
			return Normalize(c), true
		}
	}
	return "", false
}

// ---------------------------------------------------------------- dir

type Dir struct {
	root  string
	files map[string]string // norm -> real relative path
}

func NewDir(root string) (*Dir, error) {
	d := &Dir{root: root, files: map[string]string{}}
	err := filepath.WalkDir(root, func(p string, e os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if e.IsDir() {
			if e.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		d.files[Normalize(rel)] = rel
		return nil
	})
	return d, err
}

func (d *Dir) Name() string { return d.root }

func (d *Dir) Files() []string {
	out := make([]string, 0, len(d.files))
	for k := range d.files {
		out = append(out, k)
	}
	return out
}

func (d *Dir) Read(n string) ([]byte, error) {
	r, ok := d.files[n]
	if !ok {
		return nil, os.ErrNotExist
	}
	return os.ReadFile(filepath.Join(d.root, r))
}
