package main

import (
	"crypto/sha1"
	"encoding/hex"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gethiox/BAR-Extractor/internal/blender"
	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/replay"
	"github.com/gethiox/BAR-Extractor/internal/textures"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

type replayCmd struct {
	commonFlags
	out        string
	cache      string
	engineDir  string
	barData    multiFlag
	from, to   string
	region     string
	area       string
	margin     float64
	quality    string
	fps        int
	interp     string
	scale      float64
	engine     string
	texLevel   int
	recording  string
	recordOnly bool
	infoOnly   bool
	noMap      bool
	content    multiFlag
	minLife    float64
	keep       bool
	noFX       bool
	noFeatures bool
	scan       bool
	video      string
	camera     string
	videoSize  string
	preset     string
	commands   bool
	options    multiFlag
	offscreen  bool
	warm       float64
	split      int
	splitStr   string
}

func cmdReplay(args []string) error {
	c := &replayCmd{}
	fs := flag.NewFlagSet("replay", flag.ExitOnError)
	c.register(fs)
	fs.StringVar(&c.out, "out", "", "output directory (default: ./<replay name>)")
	fs.StringVar(&c.cache, "cache", "", "cache directory for engines, game content and recordings (default: user cache dir/barex)")
	fs.StringVar(&c.engineDir, "engine-dir", "", "use this unpacked engine instead of downloading the replay's version")
	fs.Var(&c.barData, "bar-data", "existing BAR data dir to take engines/games/maps from (repeatable; default: auto-detected install)")
	fs.StringVar(&c.from, "from", "", "start time (m:ss, h:mm:ss, or frame number with an 'f' suffix)")
	fs.StringVar(&c.to, "to", "", "end time (same format); default: end of game")
	fs.StringVar(&c.region, "region", "", "only record units inside x1,z1,x2,z2 (elmos, map coordinates)")
	fs.StringVar(&c.area, "area", "", "only record units around x,z,radius (elmos)")
	fs.Float64Var(&c.margin, "margin", 400, "extra border around --region/--area so units walking in are kept (elmos)")
	fs.StringVar(&c.quality, "quality", "high", "keyframe reduction: full (every engine frame), high, medium, low")
	fs.IntVar(&c.fps, "fps", 60, "scene frame rate (game data is 30 Hz; 60 = smooth 2x interpolation)")
	fs.StringVar(&c.interp, "interp", "linear", "keyframe interpolation: linear (engine exact) or bezier")
	fs.Float64Var(&c.scale, "scale", 0.1, "Blender units per elmo")
	fs.StringVar(&c.engine, "engine", "cycles", "render engine preset for the exported assets: eevee or cycles")
	fs.IntVar(&c.texLevel, "texture-level", 1, "map texture resolution (0 = full, 1 = 1/2, 2 = 1/4)")
	fs.StringVar(&c.recording, "recording", "", "use an existing .bxr recording instead of running the engine")
	fs.BoolVar(&c.recordOnly, "record-only", false, "only run the engine and write the recording")
	fs.BoolVar(&c.infoOnly, "info", false, "print replay information and exit")
	fs.StringVar(&c.splitStr, "split", "", "bake consecutive chunks of this length (e.g. 5:00) into separate .blend files (keeps memory bounded for long games)")
	fs.StringVar(&c.video, "video", "", "render the window with the real game client into this video (.mp4) or PNG folder, instead of baking a .blend")
	fs.StringVar(&c.camera, "camera", "", "video camera: blend:<baked.blend>[:<camera object>] (animate a camera in a baked replay scene), player:<name or id> (that player's own camera), or empty for the default spectator view")
	fs.StringVar(&c.videoSize, "video-size", "1920x1080", "video resolution")
	fs.StringVar(&c.preset, "preset", "ultra", "BAR graphics preset for videos (low, medium, high, ultra) or 'keep'")
	fs.BoolVar(&c.commands, "commands", false, "videos: show players' commands (command lines, clicks) and cursors")
	fs.Var(&c.options, "option", "videos: set one BAR graphics option after the preset, id=value (repeatable, e.g. shadowslider=3)")
	fs.BoolVar(&c.offscreen, "offscreen", false, "videos (Linux): render in a virtual X server (xvfb-run) instead of a window; automatic when there is no display")
	fs.Float64Var(&c.warm, "warm", 3, "videos: seconds simulated before --from so effects already run")
	fs.BoolVar(&c.scan, "scan", false, "quickly re-simulate the whole game (no animation data) and list the biggest battles with ready-made --from/--to/--area flags")
	fs.BoolVar(&c.noMap, "no-map", false, "do not export the map")
	fs.Var(&c.content, "content", "extra content for map features (repeatable, see 'BAR-Extractor map -h')")
	fs.Float64Var(&c.minLife, "min-life", 0, "skip units that live shorter than this many seconds in the window")
	fs.BoolVar(&c.keep, "keep-temp", false, "keep intermediate files")
	fs.BoolVar(&c.noFX, "no-fx", false, "skip projectiles, beams and explosions")
	fs.BoolVar(&c.noFeatures, "no-features", false, "skip wrecks and map features (trees, rocks)")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: BAR-Extractor replay [flags] <replay.sdfz>")
		fs.PrintDefaults()
	}
	fs.Parse(args)
	if fs.NArg() != 1 {
		fs.Usage()
		return fmt.Errorf("one replay file expected")
	}
	return c.run(fs.Arg(0))
}

// parseTime returns a game frame for "m:ss", "h:mm:ss", "123f" or seconds.
func parseTime(s string) (int, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return -1, nil
	}
	if strings.HasSuffix(s, "f") {
		return strconv.Atoi(strings.TrimSuffix(s, "f"))
	}
	if strings.HasPrefix(s, "f") {
		return strconv.Atoi(strings.TrimPrefix(s, "f"))
	}
	parts := strings.Split(s, ":")
	secs := 0.0
	for _, p := range parts {
		v, err := strconv.ParseFloat(p, 64)
		if err != nil {
			return 0, fmt.Errorf("bad time %q", s)
		}
		secs = secs*60 + v
	}
	return int(secs * 30), nil
}

func parseFloats(s string, n int) ([]float64, error) {
	p := strings.Split(s, ",")
	if len(p) != n {
		return nil, fmt.Errorf("expected %d comma separated numbers in %q", n, s)
	}
	out := make([]float64, n)
	for i := range p {
		v, err := strconv.ParseFloat(strings.TrimSpace(p[i]), 64)
		if err != nil {
			return nil, err
		}
		out[i] = v
	}
	return out, nil
}

func (c *replayCmd) run(demoPath string) error {
	t0 := time.Now()
	d, err := replay.ReadDemo(demoPath)
	if err != nil {
		return err
	}
	fmt.Fprintf(os.Stderr, "replay: %s on %s, engine %s, %s game time, %d teams\n", d.Game, d.Map, d.Engine, d.Duration(), len(d.Teams))
	if c.infoOnly {
		for _, t := range d.Teams {
			fmt.Printf("  team %2d ally %d %-8s %s\n", t.ID, t.Ally, t.Side, strings.Join(d.TeamPlayers(t.ID), ", "))
		}
		return nil
	}
	from, err := parseTime(c.from)
	if err != nil {
		return err
	}
	if from < 0 {
		from = 0
	}
	to, err := parseTime(c.to)
	if err != nil {
		return err
	}
	var region *[4]float64
	if c.region != "" {
		v, err := parseFloats(c.region, 4)
		if err != nil {
			return err
		}
		region = &[4]float64{min(v[0], v[2]), min(v[1], v[3]), max(v[0], v[2]), max(v[1], v[3])}
	} else if c.area != "" {
		v, err := parseFloats(c.area, 3)
		if err != nil {
			return err
		}
		region = &[4]float64{v[0] - v[2], v[1] - v[2], v[0] + v[2], v[1] + v[2]}
	}
	if c.splitStr != "" {
		if c.split, err = parseTime(c.splitStr); err != nil {
			return err
		}
	}
	tolLoc, tolRot, err := replay.QualityTolerances(c.quality)
	if err != nil {
		return err
	}
	cache := c.cache
	if cache == "" {
		ucd, _ := os.UserCacheDir()
		cache = filepath.Join(ucd, "barex")
	}
	cache, _ = filepath.Abs(cache)
	out := c.out
	if out == "" {
		out = strings.TrimSuffix(filepath.Base(demoPath), filepath.Ext(demoPath))
	}
	out, _ = filepath.Abs(out)
	os.MkdirAll(out, 0o755)

	env := replay.NewEnv(cache)
	env.Verbose = c.verbose
	env.Engine = c.engineDir
	env.ExtraDataDirs = append(env.ExtraDataDirs, c.barData...)
	if len(c.barData) == 0 {
		for _, dd := range defaultGameDirs() {
			if st, err := os.Stat(dd); err == nil && st.IsDir() {
				env.ExtraDataDirs = append(env.ExtraDataDirs, dd)
			}
		}
	}

	// ---- engine + content (also needed for unit models later)
	engineDir, err := env.EnsureEngine(d.Engine)
	if err != nil {
		return err
	}
	gamePkg, mapArch, err := env.EnsureContent(engineDir, d)
	if err != nil {
		return err
	}

	if c.video != "" {
		return c.runVideo(env, engineDir, d, from, to)
	}

	if c.scan {
		h := sha1.Sum([]byte(fmt.Sprintf("%x|scan|v3", d.GameID)))
		os.MkdirAll(filepath.Join(cache, "recordings"), 0o755)
		sp := filepath.Join(cache, "recordings", "scan_"+hex.EncodeToString(h[:8])+".bxr")
		if !replay.Complete(sp) {
			fmt.Fprintln(os.Stderr, "scanning the replay in the headless engine...")
			if err := env.Record(engineDir, d, replay.RecordConfig{From: 0, To: -1, Light: true}, sp); err != nil {
				return err
			}
		}
		rec, err := replay.ReadRecording(sp)
		if err != nil {
			return err
		}
		fmt.Printf("biggest battles in %s (%s):\n", filepath.Base(demoPath), d.Duration())
		replay.PrintHotspots(os.Stdout, replay.FindHotspots(rec, 30*30, 1024, 12))
		return nil
	}

	// ---- recording
	recPath := c.recording
	if recPath == "" {
		h := sha1.Sum([]byte(fmt.Sprintf("%x|%d|%d|%v|%g|v3", d.GameID, from, to, region, c.margin)))
		os.MkdirAll(filepath.Join(cache, "recordings"), 0o755)
		recPath = filepath.Join(cache, "recordings", hex.EncodeToString(h[:8])+".bxr")
		if replay.Complete(recPath) {
			fmt.Fprintln(os.Stderr, "using cached recording", recPath)
		} else {
			fmt.Fprintln(os.Stderr, "re-simulating the replay in the headless engine (roughly real time for big games)...")
			tr := time.Now()
			if err := env.Record(engineDir, d, replay.RecordConfig{From: from, To: to, Region: region, Margin: c.margin}, recPath); err != nil {
				return err
			}
			fmt.Fprintf(os.Stderr, "recorded in %s\n", time.Since(tr).Round(time.Second))
		}
	}
	if c.recordOnly {
		fmt.Println(recPath)
		return nil
	}
	rec, err := replay.ReadRecording(recPath)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "recording:", rec.Stats())

	// ---- unit models of this exact game version
	lib := filepath.Join(out, "lib")
	exe, err := blender.Find(c.blender)
	if err != nil {
		return err
	}
	vf := vfs.New()
	if err := vf.Mount(gamePkg); err != nil {
		return fmt.Errorf("mount %s: %w", gamePkg, err)
	}
	g, err := game.Load(vf)
	if err != nil {
		return err
	}
	used := map[string]bool{}
	for _, u := range rec.Units {
		if to >= 0 && u.Start > to {
			continue
		}
		if u.End >= 0 && u.End < from {
			continue
		}
		used[u.Def.Name] = true
	}
	// wrecks on the field need their unit's export (the wreck models live there)
	if !c.noFeatures {
		for _, f := range rec.Features {
			if (f.End >= 0 && f.End < from) || (to >= 0 && f.Start > to) {
				continue
			}
			if u := replay.WreckUnit(f.Name); u != "" {
				used[u] = true
			}
		}
	}
	var names []string
	blends := map[string]string{}
	for n := range used {
		u, ok := g.Units[n]
		if !ok || u.Object == "" {
			continue
		}
		p := filepath.Join(lib, "units", u.Faction, n+".blend")
		blends[n] = p
		if _, err := os.Stat(p); err != nil {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	if len(names) > 0 {
		fmt.Fprintf(os.Stderr, "exporting %d unit types...\n", len(names))
		args := []string{"--game", gamePkg, "--out", lib, "--units", strings.Join(names, ","), "--no-scene",
			"--engine", c.engine, "--scale", fmt.Sprint(c.scale), "--jobs", fmt.Sprint(c.jobs)}
		if exe != "" {
			args = append(args, "--blender", exe)
		}
		if c.verbose {
			args = append(args, "-v")
		}
		if err := cmdUnits(args); err != nil {
			fmt.Fprintln(os.Stderr, "warning: unit export:", err)
		}
	}
	for n, p := range blends {
		if _, err := os.Stat(p); err != nil {
			delete(blends, n)
		}
	}
	// piece rest offsets for turning engine piece transforms into pose
	ex := unitexport.New(g, textures.NewCache(vf, os.TempDir()), unitexport.DefaultOptions())
	rest := map[string]replay.PieceRest{}
	radius := map[string]float64{}
	for n := range blends {
		u := g.Units[n]
		m, err := ex.LoadModel(n, u.Object)
		if err != nil {
			continue
		}
		pr := replay.PieceRest{}
		for _, p := range m.Pieces {
			pr[p.Name] = p.Offset
		}
		rest[n] = pr
		radius[n] = m.Radius
	}

	// ---- map
	mapBlend := ""
	if !c.noMap {
		mname := strings.TrimSuffix(filepath.Base(mapArch), filepath.Ext(mapArch))
		mapBlend = filepath.Join(lib, "maps", mname, mname+".blend")
		if _, err := os.Stat(mapBlend); err != nil {
			fmt.Fprintln(os.Stderr, "exporting map", d.Map, "...")
			args := []string{"--game", gamePkg, "--out", lib, "--engine", c.engine,
				"--texture-level", fmt.Sprint(c.texLevel), "--scale", fmt.Sprint(c.scale), "--blender", exe}
			for _, x := range c.content {
				args = append(args, "--content", x)
			}
			args = append(args, mapArch)
			if err := cmdMap(args); err != nil {
				fmt.Fprintln(os.Stderr, "warning: map export:", err)
			}
			// cmd_map nests output by map name
			if _, err := os.Stat(mapBlend); err != nil {
				m, _ := filepath.Glob(filepath.Join(lib, "maps", "*", "*.blend"))
				if len(m) > 0 {
					mapBlend = m[0]
				} else {
					mapBlend = ""
				}
			}
		}
	}

	// ---- bake
	tmp := filepath.Join(out, ".barex_tmp")
	os.MkdirAll(tmp, 0o755)
	bakeJSON := filepath.Join(tmp, "bake.json")
	bakeBlob := filepath.Join(tmp, "bake.bin")
	interp := "LINEAR"
	if strings.EqualFold(c.interp, "bezier") {
		interp = "BEZIER"
	}
	opt := replay.BakeOptions{Scale: c.scale, FPS: c.fps, MapX: float64(rec.MapX), MapZ: float64(rec.MapZ),
		TolLoc: tolLoc, TolRot: tolRot, Interp: interp, From: from, To: to, MinLife: int(c.minLife * 30),
		NoFeatures: c.noFeatures}
	if region != nil {
		m := c.margin
		opt.Region = &[4]float64{region[0] - m, region[1] - m, region[2] + m, region[3] + m}
	}
	if c.area != "" {
		v, _ := parseFloats(c.area, 3)
		opt.Focus = &[3]float64{v[0], v[1], v[2]}
	} else if region != nil {
		opt.Focus = &[3]float64{(region[0] + region[2]) / 2, (region[1] + region[3]) / 2, math.Max(region[2]-region[0], region[3]-region[1]) / 2}
	}
	shields := map[string][2]float64{}
	for n := range blends {
		if r, pw := replay.ShieldInfo(g, n); r > 0 {
			shields[n] = [2]float64{r, pw}
		}
	}
	in := replay.BakeInput{Rest: rest, Blends: blends, UnitRadius: radius, Shields: shields}
	if !c.noFX {
		usedW := map[int]bool{}
		for _, p := range rec.Projs {
			if p.Weapon >= 0 {
				usedW[p.Weapon] = true
			}
		}
		in.FX = replay.MakeWeaponFX(g, rec.Weapons, usedW, c.scale)
	}
	// whole window, or consecutive chunks (--split) baked into separate files
	type chunk struct{ from, to int }
	end := rec.Last
	if to >= 0 && to < end {
		end = to
	}
	chunks := []chunk{{from, to}}
	if c.split > 0 {
		chunks = nil
		for f := max(from, rec.First); f <= end; f += c.split {
			e := min(f+c.split-1, end)
			// fold a short tail into the previous part
			if n := len(chunks); n > 0 && end-f < c.split/4 {
				chunks[n-1].to = end
				break
			}
			chunks = append(chunks, chunk{f, e})
		}
	}
	base := strings.TrimSuffix(filepath.Base(demoPath), filepath.Ext(demoPath))
	runner := &blender.Runner{Exe: exe, Verbose: c.verbose}
	for ci, ch := range chunks {
		opt.From, opt.To = ch.from, ch.to
		man, err := replay.Bake(rec, in, opt, bakeJSON, bakeBlob)
		if err != nil {
			return err
		}
		nfx := 0
		for _, p := range man.FX {
			nfx += len(p.Objects)
		}
		if len(chunks) > 1 {
			fmt.Fprintf(os.Stderr, "[part %d/%d] ", ci+1, len(chunks))
		}
		fmt.Fprintf(os.Stderr, "baked %d units (%d types), %d effect objects, %d frames at %d fps\n", len(man.Units), len(man.Defs), nfx, man.FrameEnd, man.FPS)
		name := base
		if ch.from > 0 || ch.to >= 0 {
			e := end
			if ch.to >= 0 && ch.to < e {
				e = ch.to
			}
			name += fmt.Sprintf("_%s-%s", fmtTime(ch.from), fmtTime(e))
		}
		outBlend := filepath.Join(out, name+".blend")
		if err := runner.RunReplay(bakeJSON, mapBlend, outBlend); err != nil {
			return err
		}
		fmt.Fprintln(os.Stderr, "wrote", outBlend)
	}
	if !c.keep {
		os.RemoveAll(tmp)
	}
	fmt.Fprintf(os.Stderr, "done in %s\n", time.Since(t0).Round(time.Second))
	return nil
}

func fmtTime(frame int) string {
	s := frame / 30
	return fmt.Sprintf("%dm%02ds", s/60, s%60)
}

func (c *replayCmd) runVideo(env *replay.Env, engineDir string, d *replay.Demo, from, to int) error {
	if to < 0 {
		to = d.GameTime * 30
	}
	if to <= from {
		return fmt.Errorf("--to must be after --from")
	}
	var w, h int
	if _, err := fmt.Sscanf(c.videoSize, "%dx%d", &w, &h); err != nil || w < 64 || h < 64 {
		return fmt.Errorf("bad --video-size %q", c.videoSize)
	}
	vc := replay.VideoConfig{From: from, To: to, FPS: c.fps, Width: w, Height: h, Warm: int(c.warm * 30),
		Preset: c.preset, Commands: c.commands, Options: c.options, CamPlayer: -1, CamDelay: 10, Keep: c.keep}
	if strings.EqualFold(vc.Preset, "keep") {
		vc.Preset = ""
	}
	vc.Offscreen = c.offscreen || (runtime.GOOS == "linux" && os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "")
	out, _ := filepath.Abs(c.video)
	vc.Out = out
	steps := 1
	if c.fps >= 60 {
		steps = 2
	}
	switch {
	case strings.HasPrefix(c.camera, "blend:"):
		spec := strings.TrimPrefix(c.camera, "blend:")
		camName := ""
		if i := strings.LastIndex(spec, ".blend:"); i >= 0 {
			camName = spec[i+7:]
			spec = spec[:i+6]
		}
		exe, err := blender.Find(c.blender)
		if err != nil {
			return err
		}
		tmp, err := os.CreateTemp("", "barex-cam-*.json")
		if err != nil {
			return err
		}
		tmp.Close()
		defer os.Remove(tmp.Name())
		runner := &blender.Runner{Exe: exe, Verbose: c.verbose}
		if err := runner.ExportCamera(spec, tmp.Name(), from, to, steps, w, h, camName); err != nil {
			return err
		}
		if vc.CamKeys, err = replay.ReadCameraExport(tmp.Name()); err != nil {
			return err
		}
	case strings.HasPrefix(c.camera, "player:"):
		who := strings.TrimPrefix(c.camera, "player:")
		id := -1
		if n, err := strconv.Atoi(who); err == nil {
			id = n
		} else {
			for _, p := range d.Players {
				if strings.EqualFold(p.Name, who) {
					id = p.ID
				}
			}
		}
		if id < 0 {
			var names []string
			for _, p := range d.Players {
				if !p.Spectator {
					names = append(names, p.Name)
				}
			}
			return fmt.Errorf("player %q not in this replay (players: %s)", who, strings.Join(names, ", "))
		}
		vc.CamPlayer = id
	case c.camera == "" || c.camera == "default":
	default:
		return fmt.Errorf("unknown --camera %q (blend:<file>, player:<name>)", c.camera)
	}
	if gamePkg := env.GamePackage(d.Game); gamePkg != "" {
		vf := vfs.New()
		if err := vf.Mount(gamePkg); err == nil {
			vc.DisableWidgets = replay.InterfaceWidgets(vf)
		}
	}
	fmt.Fprintf(os.Stderr, "rendering %s-%s with the game client at %dx%d, %d fps...\n", fmtTime(from), fmtTime(to), w, h, map[bool]int{true: 60, false: 30}[steps == 2])
	return env.Video(engineDir, d, vc)
}
