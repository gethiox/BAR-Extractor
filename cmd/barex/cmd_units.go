package main

import (
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gethiox/BAR-Extractor/internal/anim"
	"github.com/gethiox/BAR-Extractor/internal/blender"
	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/img"
	"github.com/gethiox/BAR-Extractor/internal/scene"
	"github.com/gethiox/BAR-Extractor/internal/textures"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
)

type unitsCmd struct {
	commonFlags
	out        string
	units      string
	factions   string
	compact    bool
	padding    int
	pot        bool
	noAnims    bool
	noWrecks   bool
	catalog    bool
	only       string
	engine     string
	scale      float64
	teamColor  string
	pack       string
	keep       bool
	noScene    bool
	aimHeading float64
	aimPitch   float64
	emission   float64
	batch      int
	animSecs   float64
	dryRun     bool
	pngBest    bool
}

func cmdUnits(args []string) error {
	c := &unitsCmd{}
	fs := flag.NewFlagSet("units", flag.ExitOnError)
	c.register(fs)
	fs.StringVar(&c.out, "out", "bar_export", "output directory")
	fs.StringVar(&c.units, "units", "", "comma separated unit names to export (default: all units of --factions)")
	fs.StringVar(&c.factions, "factions", "arm,cor,leg", "factions to export: arm,cor,leg,raptor,scav,other or 'all'")
	fs.BoolVar(&c.compact, "compact", false, "optimize texture usage: build a small per-unit texture from only the atlas regions the unit's UVs use")
	fs.IntVar(&c.padding, "padding", 4, "texel padding around UV islands in --compact mode")
	fs.BoolVar(&c.pot, "pot", false, "round compact textures up to power-of-two sizes")
	fs.BoolVar(&c.noAnims, "no-anims", false, "skip baking script animations")
	fs.BoolVar(&c.noWrecks, "no-wrecks", false, "skip wreck/heap models")
	fs.BoolVar(&c.catalog, "catalog", false, "additionally write one catalog .blend per faction with all its units laid out in a grid")
	fs.StringVar(&c.only, "only", "", "'catalog' to write only the catalog files")
	fs.StringVar(&c.engine, "engine", "eevee", "render engine preset: eevee or cycles")
	fs.Float64Var(&c.scale, "scale", 0.1, "Blender units per engine unit (elmo)")
	fs.StringVar(&c.teamColor, "team-color", "0054ff", "default team color (RRGGBB or r,g,b)")
	fs.StringVar(&c.pack, "pack-textures", "auto", "pack textures into the .blend: yes, no, auto (= yes with --compact)")
	fs.BoolVar(&c.keep, "keep-temp", false, "keep the intermediate manifest/blob files")
	fs.BoolVar(&c.noScene, "no-scene", false, "do not add camera/light/world to per-unit files")
	fs.Float64Var(&c.aimHeading, "aim-heading", 45, "weapon heading (degrees, + = left) used when baking aim/fire actions")
	fs.Float64Var(&c.aimPitch, "aim-pitch", 10, "weapon pitch (degrees) used when baking aim/fire actions")
	fs.Float64Var(&c.animSecs, "anim-seconds", 6, "maximum simulated seconds per baked action")
	fs.Float64Var(&c.emission, "emission", 6, "emission strength of self-illuminated parts (tex2 red channel); editable later in the shared \"BAR Emission\" node group")
	fs.BoolVar(&c.pngBest, "png-best", false, "use maximum PNG compression for written textures (smaller, slower)")
	fs.IntVar(&c.batch, "batch", 8, "files built per Blender process")
	fs.BoolVar(&c.dryRun, "dry-run", false, "parse models/scripts and bake animations without running Blender (validation)")
	fs.Parse(args)
	return c.run()
}

func (c *unitsCmd) run() error {
	t0 := time.Now()
	vf, err := c.openGame()
	if err != nil {
		return err
	}
	g, err := game.Load(vf)
	if err != nil {
		return err
	}
	exe, err := blender.Find(c.blender)
	if err != nil && !c.dryRun {
		return err
	}
	tc, err := parseColor(c.teamColor)
	if err != nil {
		return err
	}
	out, _ := filepath.Abs(c.out)
	img.SetPNGCompression(c.pngBest)
	opt := unitexport.DefaultOptions()
	opt.Scale = c.scale
	opt.Compact = c.compact
	opt.Padding = c.padding
	opt.PowerOfTwo = c.pot
	opt.Animations = !c.noAnims
	opt.Wrecks = !c.noWrecks
	opt.TeamColor = tc
	opt.AimHeading = c.aimHeading
	opt.AimPitch = c.aimPitch
	opt.AnimSeconds = c.animSecs
	opt.Verbose = c.verbose
	tex := textures.NewCache(vf, filepath.Join(out, "textures"))
	ex := unitexport.New(g, tex, opt)
	if opt.Animations {
		ex.Baker = anim.NewBaker(g, anim.Options{
			Seconds: c.animSecs, AimHeading: c.aimHeading, AimPitch: c.aimPitch, Scale: c.scale, Verbose: c.verbose,
		})
	}
	pack := c.pack == "yes" || c.pack == "true" || (c.pack == "auto" && c.compact)

	// ---- select units
	var list []*game.UnitDef
	if c.units != "" {
		for _, n := range splitList(c.units) {
			u, ok := g.Units[n]
			if !ok {
				return fmt.Errorf("unknown unit %q", n)
			}
			list = append(list, u)
		}
	} else {
		fac := map[string]bool{}
		if c.factions != "all" {
			for _, f := range splitList(c.factions) {
				fac[f] = true
			}
		}
		list = g.SortedUnits(fac)
	}
	// skip units without models
	var units []*game.UnitDef
	for _, u := range list {
		if u.Object != "" {
			units = append(units, u)
		}
	}
	fmt.Fprintf(os.Stderr, "exporting %d units to %s\n", len(units), out)

	settings := scene.Settings{
		FPS: 30, PackTextures: pack, Engine: strings.ToUpper(c.engine), SetupScene: !c.noScene,
		TeamColor: tc, AOStrength: 1.0, EmissionStrength: c.emission, Scale: c.scale, Purge: true,
	}
	if settings.Engine != "CYCLES" {
		settings.Engine = "EEVEE"
	}

	runner := &blender.Runner{Exe: exe, Verbose: c.verbose}
	defer runner.Cleanup()

	type job struct {
		manifest string
		files    []string
	}
	jobs := make(chan job, 64)
	var wg sync.WaitGroup
	var failMu sync.Mutex
	var failures []string
	// blender workers consume manifests in batches
	batchCh := make(chan []job, c.jobs*2)
	for w := 0; w < c.jobs; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for batch := range batchCh {
				var ms []string
				for _, j := range batch {
					ms = append(ms, j.manifest)
				}
				if c.dryRun {
					ms = nil
				}
				if len(ms) == 0 {
				} else if err := runner.Build(ms...); err != nil {
					failMu.Lock()
					failures = append(failures, fmt.Sprintf("%v: %v", ms, err))
					failMu.Unlock()
				}
				if !c.keep {
					for _, j := range batch {
						for _, f := range j.files {
							os.Remove(f)
						}
					}
				}
			}
		}()
	}
	go func() {
		var cur []job
		for j := range jobs {
			cur = append(cur, j)
			if len(cur) >= c.batch {
				batchCh <- cur
				cur = nil
			}
		}
		if len(cur) > 0 {
			batchCh <- cur
		}
		close(batchCh)
	}()

	finish := func(b *unitexport.Build) error {
		if err := b.Blob.Close(); err != nil {
			return err
		}
		mp := strings.TrimSuffix(b.M.Output, ".blend") + ".barex.json"
		if err := b.M.Write(mp); err != nil {
			return err
		}
		jobs <- job{manifest: mp, files: append([]string{mp, b.M.BlobPath}, b.TempFiles...)}
		return nil
	}

	// ---- per unit files (prepared in parallel)
	if c.only != "catalog" {
		sem := make(chan struct{}, max(2, c.jobs))
		var pwg sync.WaitGroup
		for i, u := range units {
			sem <- struct{}{}
			pwg.Add(1)
			go func(i int, u *game.UnitDef) {
				defer pwg.Done()
				defer func() { <-sem }()
				dir := filepath.Join(out, "units", u.Faction)
				os.MkdirAll(dir, 0o755)
				blend := filepath.Join(dir, u.Name+".blend")
				texDir := filepath.Join(dir, "textures")
				if pack {
					texDir = filepath.Join(out, ".barex_tmp", u.Name)
				}
				b, err := unitexport.NewBuild(blend, texDir)
				if err != nil {
					log.Printf("%s: %v", u.Name, err)
					return
				}
				b.TempTextures = pack
				b.M.Settings = settings
				if err := c.addUnitWithWrecks(ex, b, u, [3]float64{}); err != nil {
					log.Printf("skip %s: %v", u.Name, err)
					b.Blob.Close()
					os.Remove(b.M.BlobPath)
					return
				}
				if err := finish(b); err != nil {
					log.Printf("%s: %v", u.Name, err)
				}
				if c.verbose {
					fmt.Fprintf(os.Stderr, "[%d/%d] prepared %s\n", i+1, len(units), u.Name)
				}
			}(i, u)
		}
		pwg.Wait()
	}

	// ---- catalogs
	if c.catalog || c.only == "catalog" {
		byFac := map[string][]*game.UnitDef{}
		for _, u := range units {
			byFac[u.Faction] = append(byFac[u.Faction], u)
		}
		facs := make([]string, 0, len(byFac))
		for f := range byFac {
			facs = append(facs, f)
		}
		sort.Strings(facs)
		for _, f := range facs {
			if err := c.buildCatalog(ex, out, f, byFac[f], settings, finish); err != nil {
				log.Printf("catalog %s: %v", f, err)
			}
		}
	}
	close(jobs)
	wg.Wait()
	if !c.keep {
		os.RemoveAll(filepath.Join(out, ".barex_tmp"))
	}
	if len(failures) > 0 {
		for _, f := range failures {
			fmt.Fprintln(os.Stderr, "FAILED:", f)
		}
		return fmt.Errorf("%d blender batches failed", len(failures))
	}
	fmt.Fprintf(os.Stderr, "done in %s\n", time.Since(t0).Round(time.Second))
	return nil
}

// addUnitWithWrecks adds the unit, its wrecks (in a hidden collection)
// and configures the camera framing.
func (c *unitsCmd) addUnitWithWrecks(ex *unitexport.Exporter, b *unitexport.Build, u *game.UnitDef, loc [3]float64) error {
	coll := u.Name
	b.Collection(coll, "")
	m, err := ex.AddUnit(b, u, coll, loc)
	if err != nil {
		return err
	}
	if ex.Opt.Animations {
		b.M.Settings.ActiveAction = "idle"
		for _, o := range b.M.Objects {
			for _, a := range o.Actions {
				if a.FrameEnd > b.M.Settings.FrameEnd {
					b.M.Settings.FrameEnd = a.FrameEnd
				}
			}
		}
	}
	if b.M.Settings.FrameEnd == 0 {
		b.M.Settings.FrameEnd = 120
	}
	// frame the geometry that is visible at rest (scripts hide flares,
	// cosmetics and helper pieces)
	cx := (m.VisMinB[0] + m.VisMaxB[0]) / 2
	cy := (m.VisMinB[1] + m.VisMaxB[1]) / 2
	cz := (m.VisMinB[2] + m.VisMaxB[2]) / 2
	ex2, ey2, ez2 := m.VisMaxB[0]-m.VisMinB[0], m.VisMaxB[1]-m.VisMinB[1], m.VisMaxB[2]-m.VisMinB[2]
	r := math.Sqrt(ex2*ex2+ey2*ey2+ez2*ez2) / 2 * 0.75
	b.M.Settings.CameraTarget = [3]float64{loc[0] + cx, loc[1] + cy, loc[2] + cz}
	b.M.Settings.CameraRadius = r
	if ex.Opt.Wrecks && len(u.Wrecks) > 0 {
		wc := u.Name + " wrecks"
		b.Collection(wc, "")
		for i := range b.M.Collections {
			if b.M.Collections[i].Name == wc {
				b.M.Collections[i].Hidden = true
			}
		}
		x := m.MaxB[0] - m.MinB[0]
		off := loc[0] + x*1.3
		for _, w := range u.Wrecks {
			wm, err := ex.AddStatic(b, w.Name, w.Object, wc, [3]float64{off, loc[1], loc[2]}, map[string]any{
				"bar_feature": w.Name, "bar_model": w.Object, "bar_unit": u.Name,
			})
			if err != nil {
				log.Printf("%s wreck %s: %v", u.Name, w.Name, err)
				continue
			}
			off += (wm.MaxB[0] - wm.MinB[0]) * 1.3
		}
	}
	return nil
}

func (c *unitsCmd) buildCatalog(ex *unitexport.Exporter, out, fac string, units []*game.UnitDef, settings scene.Settings,
	finish func(*unitexport.Build) error) error {
	dir := filepath.Join(out, "catalog")
	os.MkdirAll(dir, 0o755)
	blend := filepath.Join(dir, fac+".blend")
	texDir := filepath.Join(dir, "textures_"+fac)
	pack := settings.PackTextures
	if pack {
		texDir = filepath.Join(out, ".barex_tmp", "catalog_"+fac)
	}
	b, err := unitexport.NewBuild(blend, texDir)
	if err != nil {
		return err
	}
	b.TempTextures = pack
	settings.SetupScene = false
	b.M.Settings = settings
	// group by subfolder (bots, vehicles, buildings, ...)
	sort.SliceStable(units, func(i, j int) bool {
		if units[i].Subfolder != units[j].Subfolder {
			return units[i].Subfolder < units[j].Subfolder
		}
		return units[i].Name < units[j].Name
	})
	// measure models for a compact shelf layout
	type item struct {
		u      *game.UnitDef
		w, d   float64
		cx, cy float64
	}
	var items []item
	area := 0.0
	for _, u := range units {
		m, err := ex.LoadModel(u.Name, u.Object)
		if err != nil {
			continue
		}
		w := m.MaxB[0] - m.MinB[0]
		d := m.MaxB[1] - m.MinB[1]
		items = append(items, item{u, w, d, (m.MaxB[0] + m.MinB[0]) / 2, (m.MaxB[1] + m.MinB[1]) / 2})
		area += (w + 1) * (d + 1)
	}
	rowWidth := math.Sqrt(area) * 1.6
	gap := 4 * c.scale * 10
	x, y, rowDepth := 0.0, 0.0, 0.0
	prevSub := ""
	for _, it := range items {
		u := it.u
		if (it.u.Subfolder != prevSub && x > 0) || x+it.w > rowWidth {
			y -= rowDepth + gap
			x, rowDepth = 0, 0
		}
		prevSub = u.Subfolder
		loc := [3]float64{x + it.w/2 - it.cx, y - it.d/2 - it.cy, 0}
		x += it.w + gap
		rowDepth = math.Max(rowDepth, it.d)
		sub := u.Subfolder
		if sub == "" {
			sub = "misc"
		}
		parent := fac + " " + sub
		b.Collection(parent, "")
		coll := u.Name
		b.Collection(coll, parent)
		if _, err := ex.AddUnit(b, u, coll, loc); err != nil {
			log.Printf("catalog %s: %v", u.Name, err)
			continue
		}
	}
	b.M.Settings.FrameEnd = 120
	b.M.Settings.ActiveAction = "idle"
	return finish(b)
}
