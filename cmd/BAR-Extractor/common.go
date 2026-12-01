package main

import (
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

// commonFlags are shared by all subcommands.
type commonFlags struct {
	game    multiFlag
	blender string
	verbose bool
	jobs    int
}

func (c *commonFlags) register(fs *flag.FlagSet) {
	fs.Var(&c.game, "game", "BAR game content: git checkout / .sdd dir, .sdz/.sd7 archive, rapid .sdp, or the BAR data dir (auto-picks byar:test). Repeatable.")
	fs.StringVar(&c.blender, "blender", "", "path to the blender executable (default: $BLENDER or PATH)")
	fs.BoolVar(&c.verbose, "v", false, "verbose output")
	fs.IntVar(&c.jobs, "jobs", max(1, runtime.NumCPU()/2), "number of parallel Blender processes")
}

// defaultGameDirs lists typical BAR installation data directories.
func defaultGameDirs() []string {
	home, _ := os.UserHomeDir()
	var d []string
	switch runtime.GOOS {
	case "windows":
		la := os.Getenv("LOCALAPPDATA")
		d = append(d, filepath.Join(la, "Programs", "Beyond-All-Reason", "data"))
	case "darwin":
		d = append(d, filepath.Join(home, "Library", "Application Support", "Beyond All Reason"))
	default:
		d = append(d,
			filepath.Join(home, ".local", "state", "Beyond All Reason"),
			filepath.Join(home, ".local", "share", "Beyond All Reason"),
			filepath.Join(home, "Beyond All Reason"),
			filepath.Join(home, ".spring"))
	}
	return d
}

// openGame mounts game content into a VFS.
func (c *commonFlags) openGame() (*vfs.FS, error) {
	fs := vfs.New()
	paths := []string(c.game)
	if len(paths) == 0 {
		for _, d := range defaultGameDirs() {
			if _, err := os.Stat(filepath.Join(d, "packages")); err == nil {
				paths = append(paths, d)
				break
			}
		}
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("no game content given; use --game <path to Beyond-All-Reason checkout or BAR data dir>")
	}
	for _, p := range paths {
		src, err := resolveGamePath(p)
		if err != nil {
			return nil, err
		}
		if c.verbose {
			fmt.Fprintln(os.Stderr, "mounting", src)
		}
		if err := fs.Mount(src); err != nil {
			return nil, fmt.Errorf("mount %s: %w", src, err)
		}
	}
	return fs, nil
}

// resolveGamePath turns a BAR data directory into the rapid package of the
// current game version; other paths are returned unchanged.
func resolveGamePath(p string) (string, error) {
	st, err := os.Stat(p)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		return p, nil
	}
	if _, err := os.Stat(filepath.Join(p, "modinfo.lua")); err == nil {
		return p, nil
	}
	pk := filepath.Join(p, "packages")
	if _, err := os.Stat(pk); err != nil {
		return p, nil
	}
	cands := rapidEntries(p)
	for _, c := range cands {
		if c.tag == "byar:test" {
			sdp := filepath.Join(pk, c.hash+".sdp")
			if _, err := os.Stat(sdp); err == nil {
				fmt.Fprintln(os.Stderr, "using game", c.name)
				return sdp, nil
			}
		}
	}
	// fall back to the newest BAR package by version number in the name
	best, bestV := "", -1
	for _, c := range cands {
		if !strings.HasPrefix(c.name, "Beyond All Reason") {
			continue
		}
		sdp := filepath.Join(pk, c.hash+".sdp")
		if _, err := os.Stat(sdp); err != nil {
			continue
		}
		v := versionNumber(c.name)
		if v > bestV {
			best, bestV = sdp, v
		}
	}
	if best != "" {
		return best, nil
	}
	sdps, _ := filepath.Glob(filepath.Join(pk, "*.sdp"))
	if len(sdps) == 0 {
		return "", fmt.Errorf("%s: no rapid packages found", p)
	}
	sort.Slice(sdps, func(i, j int) bool {
		a, _ := os.Stat(sdps[i])
		b, _ := os.Stat(sdps[j])
		return a.ModTime().After(b.ModTime())
	})
	return sdps[0], nil
}

func versionNumber(name string) int {
	// "Beyond All Reason test-27530-abcdef" -> 27530
	for _, f := range strings.FieldsFunc(name, func(r rune) bool { return r == '-' || r == ' ' || r == '.' }) {
		if n, err := strconv.Atoi(f); err == nil && n > 1000 {
			return n
		}
	}
	return 0
}

func parseColor(s string) ([3]float64, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if strings.Contains(s, ",") {
		var c [3]float64
		parts := strings.Split(s, ",")
		if len(parts) != 3 {
			return c, fmt.Errorf("bad color %q", s)
		}
		for i, p := range parts {
			v, err := strconv.ParseFloat(strings.TrimSpace(p), 64)
			if err != nil {
				return c, err
			}
			if v > 1 {
				v /= 255
			}
			c[i] = v
		}
		return c, nil
	}
	if len(s) != 6 {
		return [3]float64{}, fmt.Errorf("bad color %q (use RRGGBB or r,g,b)", s)
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil {
		return [3]float64{}, err
	}
	return [3]float64{float64(v>>16&255) / 255, float64(v>>8&255) / 255, float64(v&255) / 255}, nil
}

func splitList(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		p = strings.TrimSpace(strings.ToLower(p))
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

type rapidEntry struct{ tag, hash, name string }

// rapidEntries reads all rapid/<repo>/<game>/versions.gz indices (lines
// "tag,hash,deps,name") of a data directory.
func rapidEntries(dataDir string) []rapidEntry {
	vers, _ := filepath.Glob(filepath.Join(dataDir, "rapid", "*", "*", "versions.gz"))
	var out []rapidEntry
	for _, v := range vers {
		raw, err := os.ReadFile(v)
		if err != nil {
			continue
		}
		gz, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			continue
		}
		data, _ := io.ReadAll(gz)
		for _, line := range strings.Split(string(data), "\n") {
			f := strings.Split(line, ",")
			if len(f) >= 4 {
				out = append(out, rapidEntry{f[0], f[1], f[3]})
			}
		}
	}
	return out
}
