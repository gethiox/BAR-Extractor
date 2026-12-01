// Package textures caches decoded game textures and writes them out as
// PNG files for Blender.
package textures

import (
	"fmt"
	"image"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"

	"github.com/gethiox/BAR-Extractor/internal/img"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

type Cache struct {
	fs      *vfs.FS
	mu      sync.Mutex
	images  map[string]*entry
	written map[string]string // vfs path -> png path
	OutDir  string
}

type entry struct {
	once sync.Once
	im   *image.NRGBA
	err  error
}

func NewCache(fs *vfs.FS, outDir string) *Cache {
	return &Cache{fs: fs, images: map[string]*entry{}, written: map[string]string{}, OutDir: outDir}
}

// Get decodes (once) a texture from the VFS.
func (c *Cache) Get(p string) (*image.NRGBA, error) {
	if p == "" {
		return nil, fmt.Errorf("empty texture path")
	}
	n := vfs.Normalize(p)
	c.mu.Lock()
	e, ok := c.images[n]
	if !ok {
		e = &entry{}
		c.images[n] = e
	}
	c.mu.Unlock()
	e.once.Do(func() {
		data, err := c.fs.Read(n)
		if err != nil {
			e.err = err
			return
		}
		e.im, e.err = img.Decode(n, data)
	})
	return e.im, e.err
}

// Forget drops a decoded texture from memory.
func (c *Cache) Forget(p string) {
	c.mu.Lock()
	delete(c.images, vfs.Normalize(p))
	c.mu.Unlock()
}

// PNGName returns the output file name used for a vfs texture.
func PNGName(p string) string {
	b := path.Base(vfs.Normalize(p))
	return strings.TrimSuffix(b, path.Ext(b)) + ".png"
}

// Export writes the full texture as PNG into OutDir (once) and returns
// the absolute output path.
func (c *Cache) Export(p string) (string, error) {
	n := vfs.Normalize(p)
	c.mu.Lock()
	if w, ok := c.written[n]; ok {
		c.mu.Unlock()
		return w, nil
	}
	c.mu.Unlock()
	out := filepath.Join(c.OutDir, PNGName(n))
	if st, err := os.Stat(out); err == nil && st.Size() > 0 {
		// reuse a previous run's export
		c.mu.Lock()
		c.written[n] = out
		c.mu.Unlock()
		return out, nil
	}
	im, err := c.Get(n)
	if err != nil {
		return "", err
	}
	if err := img.SavePNG(out, im); err != nil {
		return "", err
	}
	c.mu.Lock()
	c.written[n] = out
	c.mu.Unlock()
	return out, nil
}
