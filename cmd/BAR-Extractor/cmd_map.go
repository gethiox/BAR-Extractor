package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gethiox/BAR-Extractor/internal/blender"
	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/mapx"
	"github.com/gethiox/BAR-Extractor/internal/scene"
	"github.com/gethiox/BAR-Extractor/internal/textures"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

func cmdMap(args []string) error {
	var c commonFlags
	fs := flag.NewFlagSet("map", flag.ExitOnError)
	c.register(fs)
	var content multiFlag
	fs.Var(&content, "content", "extra content archive/dir for map features (e.g. the BAR 'mapfeatures' set / Map Helper). Repeatable.")
	out := fs.String("out", "bar_export", "output directory")
	level := fs.Int("texture-level", 0, "diffuse texture resolution: 0 = full (1 texel per elmo), 1 = 1/2, 2 = 1/4, 3 = 1/8")
	step := fs.Int("mesh-step", 1, "heightmap sampling step for the terrain mesh (1 = every heightmap vertex)")
	noFeat := fs.Bool("no-features", false, "do not place map features (trees, rocks, wrecks)")
	noSplat := fs.Bool("no-splats", false, "skip detail/splat textures (diffuse + specular only)")
	noWater := fs.Bool("no-water", false, "do not add a water volume")
	noMetal := fs.Bool("no-metal", false, "do not add metal spot markers")
	noSkirt := fs.Bool("no-skirt", false, "do not close the terrain sides with walls")
	scale := fs.Float64("scale", 0.1, "Blender units per elmo")
	engine := fs.String("engine", "eevee", "render engine preset: eevee or cycles")
	keep := fs.Bool("keep-temp", false, "keep intermediate files")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: BAR-Extractor map [flags] <map.sd7|map.sdz|map.sdd> ...")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() == 0 {
		fs.Usage()
		return fmt.Errorf("no map given")
	}
	exe, err := blender.Find(c.blender)
	if err != nil {
		return err
	}
	// optional game content: wrecks, gaia units, BAR feature defs
	var g *game.Game
	var gameSources []vfs.Source
	if len(c.game) > 0 {
		for _, p := range c.game {
			src, err := resolveGamePath(p)
			if err != nil {
				return err
			}
			s, err := vfs.Open(src)
			if err != nil {
				return err
			}
			gameSources = append(gameSources, s)
		}
		gfs := vfs.New()
		for _, s := range gameSources {
			gfs.Add(s)
		}
		if g, err = game.Load(gfs); err != nil {
			fmt.Fprintln(os.Stderr, "warning: game content:", err)
			g = nil
		}
	}
	var contentSources []vfs.Source
	for _, p := range content {
		s, err := vfs.Open(p)
		if err != nil {
			return err
		}
		contentSources = append(contentSources, s)
	}
	runner := &blender.Runner{Exe: exe, Verbose: c.verbose}
	defer runner.Cleanup()
	dataDirs := c.dataDirs()
	for _, mp := range fs.Args() {
		t0 := time.Now()
		if _, err := os.Stat(mp); err != nil {
			found := findMapArchive(dataDirs, mp)
			if found == "" {
				return fmt.Errorf("map %q not found (give a path to the .sd7/.sdz)", mp)
			}
			fmt.Fprintln(os.Stderr, "using", found)
			mp = found
		}
		mapSrc, err := vfs.Open(mp)
		if err != nil {
			return err
		}
		// map archive first (highest priority), then extra content, then game
		vf := vfs.New()
		vf.Add(mapSrc)
		for _, s := range contentSources {
			vf.Add(s)
		}
		for _, s := range gameSources {
			vf.Add(s)
		}
		base := strings.TrimSuffix(filepath.Base(mp), filepath.Ext(mp))
		m, err := mapx.Load(vf, base)
		if err != nil {
			return fmt.Errorf("%s: %w", mp, err)
		}
		// archives the map depends on (e.g. "Map Helper v1" with feature sets)
		for _, dep := range m.Info.Sub("depend").Array() {
			name, _ := dep.(string)
			if name == "" {
				continue
			}
			if p := findDependency(dataDirs, name); p != "" {
				if s, err := vfs.Open(p); err == nil {
					vf.Add(s)
					if c.verbose {
						fmt.Fprintf(os.Stderr, "dependency %q: %s\n", name, p)
					}
				}
			} else if c.verbose {
				fmt.Fprintf(os.Stderr, "dependency %q not found locally\n", name)
			}
		}
		if n := m.Info.Str("name"); n != "" {
			fmt.Fprintf(os.Stderr, "map %q: %dx%d (%.0fx%.0f elmos), %d features, %d start positions\n",
				n, m.SMF.MapX/64, m.SMF.MapY/64, float64(m.SMF.MapX*8), float64(m.SMF.MapY*8), len(m.Features), len(m.Starts))
		}
		dir := filepath.Join(*out, "maps", sanitize(base))
		absDir, _ := filepath.Abs(dir)
		os.MkdirAll(absDir, 0o755)
		texDir := filepath.Join(absDir, "textures")
		ug := g
		if ug == nil {
			ug = &game.Game{FS: vf, Units: map[string]*game.UnitDef{}}
		}
		uopt := unitexport.DefaultOptions()
		uopt.Scale = *scale
		uopt.Animations = false
		ux := unitexport.New(&game.Game{FS: vf, Units: ug.Units}, textures.NewCache(vf, texDir), uopt)
		blend := filepath.Join(absDir, sanitize(base)+".blend")
		b, err := unitexport.NewBuild(blend, texDir)
		if err != nil {
			return err
		}
		eng := strings.ToUpper(*engine)
		if eng != "CYCLES" {
			eng = "EEVEE"
		}
		b.M.Settings = scene.Settings{FPS: 30, Engine: eng, SetupScene: true, Scale: *scale, FrameEnd: 1, AOStrength: 1, EmissionStrength: 6, TeamColor: uopt.TeamColor}
		ex := &mapx.Exporter{M: m, G: g, UX: ux, TexDir: texDir, Opt: mapx.ExportOptions{
			Scale: *scale, TextureLevel: *level, MeshStep: *step, Features: !*noFeat, Splats: !*noSplat,
			Water: !*noWater, MetalSpots: !*noMetal, Units: true, Skirt: !*noSkirt, Verbose: c.verbose,
		}}
		if err := ex.Build(b); err != nil {
			return err
		}
		if err := b.Blob.Close(); err != nil {
			return err
		}
		mf := strings.TrimSuffix(blend, ".blend") + ".barex.json"
		if err := b.M.Write(mf); err != nil {
			return err
		}
		if err := runner.Build(mf); err != nil {
			return err
		}
		if !*keep {
			os.Remove(mf)
			os.Remove(b.M.BlobPath)
		}
		fmt.Fprintf(os.Stderr, "wrote %s in %s\n", blend, time.Since(t0).Round(time.Second))
	}
	return nil
}

func sanitize(s string) string {
	r := strings.NewReplacer(" ", "_", "/", "_", "\\", "_", ":", "_")
	return r.Replace(s)
}

// dataDirs returns BAR data directories to search for maps/dependencies.
func (c *commonFlags) dataDirs() []string {
	var out []string
	for _, g := range c.game {
		if st, err := os.Stat(filepath.Join(g, "packages")); err == nil && st.IsDir() {
			out = append(out, g)
		}
		// a game checkout's parent may be the data dir (data/games/BAR.sdd)
		if p := filepath.Dir(filepath.Dir(g)); p != "" {
			if st, err := os.Stat(filepath.Join(p, "maps")); err == nil && st.IsDir() {
				out = append(out, p)
			}
		}
	}
	for _, d := range defaultGameDirs() {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			out = append(out, d)
		}
	}
	return out
}

func normName(s string) string {
	s = strings.ToLower(s)
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func findMapArchive(dirs []string, name string) string {
	n := normName(name)
	for _, d := range dirs {
		for _, sub := range []string{"maps", "."} {
			files, _ := filepath.Glob(filepath.Join(d, sub, "*"))
			for _, f := range files {
				ext := strings.ToLower(filepath.Ext(f))
				if ext != ".sd7" && ext != ".sdz" && ext != ".sdd" {
					continue
				}
				if strings.Contains(normName(strings.TrimSuffix(filepath.Base(f), ext)), n) {
					return f
				}
			}
		}
	}
	return ""
}

// findDependency looks for an archive by its archive name in games/,
// maps/ and the rapid package index.
func findDependency(dirs []string, name string) string {
	n := normName(name)
	for _, d := range dirs {
		for _, sub := range []string{"games", "maps", "base"} {
			files, _ := filepath.Glob(filepath.Join(d, sub, "*"))
			for _, f := range files {
				ext := strings.ToLower(filepath.Ext(f))
				if ext != ".sd7" && ext != ".sdz" && ext != ".sdd" {
					continue
				}
				if normName(strings.TrimSuffix(filepath.Base(f), ext)) == n {
					return f
				}
			}
		}
		for _, e := range rapidEntries(d) {
			if normName(e.name) == n {
				sdp := filepath.Join(d, "packages", e.hash+".sdp")
				if _, err := os.Stat(sdp); err == nil {
					return sdp
				}
			}
		}
	}
	return ""
}
