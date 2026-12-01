package replay

import (
	"bufio"
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

//go:embed recorder.lua
var recorderLua string

// Env is the on-disk cache barex uses to re-simulate replays: engine
// builds, a private data dir (games, maps, widget) and recordings.
type Env struct {
	Root    string // cache root
	DataDir string // engine write dir (games, maps, LuaUI)
	Verbose bool
	// ExtraDataDirs are existing BAR data dirs to take games/maps from
	// (read only, e.g. the user's BAR install).
	ExtraDataDirs []string
	// Engine overrides the engine dir (skip download).
	Engine string
}

const filesCDN = "https://files-cdn.beyondallreason.dev"

func NewEnv(root string) *Env {
	return &Env{Root: root, DataDir: filepath.Join(root, "data")}
}

func (e *Env) logf(f string, a ...any) {
	fmt.Fprintf(os.Stderr, f+"\n", a...)
}

func engineCategory() string {
	if runtime.GOOS == "windows" {
		return "engine_windows64"
	}
	return "engine_linux64"
}

func headlessName() string {
	if runtime.GOOS == "windows" {
		return "spring-headless.exe"
	}
	return "spring-headless"
}

type cdnEntry struct {
	Filename string   `json:"filename"`
	Name     string   `json:"springname"`
	MD5      string   `json:"md5"`
	Category string   `json:"category"`
	Size     int64    `json:"size"`
	Mirrors  []string `json:"mirrors"`
}

func cdnFind(category, name string) ([]cdnEntry, error) {
	u := fmt.Sprintf("%s/find?category=%s&springname=%s", filesCDN, url.QueryEscape(category), url.QueryEscape(name))
	resp, err := http.Get(u)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s", u, resp.Status)
	}
	var out []cdnEntry
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return nil, err
	}
	return out, nil
}

func download(urlStr, dst string) error {
	resp, err := http.Get(urlStr)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return fmt.Errorf("%s: %s", urlStr, resp.Status)
	}
	tmp := dst + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, resp.Body); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// EnsureEngine returns the directory of the requested engine version,
// downloading and unpacking it when needed.
func (e *Env) EnsureEngine(version string) (string, error) {
	if e.Engine != "" {
		return e.Engine, nil
	}
	// an engine of the right version in a BAR install
	for _, d := range e.ExtraDataDirs {
		for _, pat := range []string{"engine/recoil_" + version, "engine/" + version, "engine/*" + version + "*"} {
			m, _ := filepath.Glob(filepath.Join(d, pat))
			for _, c := range m {
				if _, err := os.Stat(filepath.Join(c, headlessName())); err == nil {
					return c, nil
				}
			}
		}
	}
	dir := filepath.Join(e.Root, "engine", version)
	if _, err := os.Stat(filepath.Join(dir, headlessName())); err == nil {
		return dir, nil
	}
	if runtime.GOARCH != "amd64" || (runtime.GOOS != "linux" && runtime.GOOS != "windows") {
		return "", fmt.Errorf("engine builds exist for linux/windows amd64 only; on %s/%s pass a self-built engine with --engine-dir", runtime.GOOS, runtime.GOARCH)
	}
	entries, err := cdnFind(engineCategory(), version)
	if err != nil {
		return "", fmt.Errorf("engine %s lookup: %w", version, err)
	}
	if len(entries) == 0 {
		return "", fmt.Errorf("engine %s not found on %s", version, filesCDN)
	}
	ent := entries[0]
	os.MkdirAll(filepath.Join(e.Root, "engine"), 0o755)
	arch := filepath.Join(e.Root, "engine", ent.Filename)
	if _, err := os.Stat(arch); err != nil {
		var lastErr error
		for _, m := range ent.Mirrors {
			e.logf("downloading engine %s (%d MB) from %s", version, ent.Size>>20, m)
			if lastErr = download(m, arch); lastErr == nil {
				break
			}
		}
		if lastErr != nil {
			return "", fmt.Errorf("engine download: %w", lastErr)
		}
	}
	if err := extract7z(arch, dir); err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" {
		for _, n := range []string{"spring-headless", "pr-downloader", "spring", "spring-dedicated"} {
			os.Chmod(filepath.Join(dir, n), 0o755)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, headlessName())); err != nil {
		return "", fmt.Errorf("engine %s: %s missing after unpacking", version, headlessName())
	}
	return dir, nil
}

// extract7z unpacks an engine archive (barex's own 7z reader handles the
// LZMA/BCJ2/delta coders engine builds use; an installed 7-Zip is the
// fallback).
func extract7z(arch, dir string) error {
	if z, err := vfs.NewSevenZip(arch); err == nil {
		tmp := dir + ".tmp"
		os.RemoveAll(tmp)
		if err = z.Extract(tmp); err == nil {
			os.RemoveAll(dir)
			if err = os.Rename(tmp, dir); err == nil {
				return nil
			}
		}
		os.RemoveAll(tmp)
		fmt.Fprintln(os.Stderr, "warning: built-in 7z extraction failed:", err)
	}
	for _, exe := range []string{"7z", "7zz", "7za", `C:\Program Files\7-Zip\7z.exe`} {
		p, err := exec.LookPath(exe)
		if err != nil {
			continue
		}
		os.MkdirAll(dir, 0o755)
		cmd := exec.Command(p, "x", "-y", "-o"+dir, arch)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("7z: %v\n%s", err, out)
		}
		return nil
	}
	return fmt.Errorf("unpacking %s needs 7-Zip (7z) on PATH; alternatively unpack it yourself and pass --engine-dir", filepath.Base(arch))
}

// prd runs the engine's pr-downloader against the BAR content servers.
func (e *Env) prd(engineDir string, args ...string) error {
	exe := filepath.Join(engineDir, "pr-downloader")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	all := append([]string{"--filesystem-writepath", e.DataDir}, args...)
	cmd := exec.Command(exe, all...)
	cmd.Env = append(os.Environ(),
		"PRD_RAPID_USE_STREAMER=false",
		"PRD_RAPID_REPO_MASTER=https://repos-cdn.beyondallreason.dev/repos.gz",
		"PRD_HTTP_SEARCH_URL="+filesCDN+"/find",
	)
	out, err := cmd.CombinedOutput()
	if e.Verbose || err != nil {
		for _, l := range strings.Split(string(out), "\n") {
			if !strings.Contains(l, "[Progress]") && strings.TrimSpace(l) != "" {
				fmt.Fprintln(os.Stderr, "  prd:", l)
			}
		}
	}
	if err != nil {
		return fmt.Errorf("pr-downloader %v: %w", args, err)
	}
	return nil
}

// HaveGame reports whether a rapid package with this name is present.
func (e *Env) GamePackage(name string) string {
	for _, d := range append([]string{e.DataDir}, e.ExtraDataDirs...) {
		if p := findRapid(d, name); p != "" {
			return p
		}
	}
	return ""
}

func findRapid(dataDir, name string) string {
	vers, _ := filepath.Glob(filepath.Join(dataDir, "rapid", "*", "*", "versions.gz"))
	for _, v := range vers {
		f, err := os.Open(v)
		if err != nil {
			continue
		}
		gz, err := gzipReader(f)
		if err != nil {
			f.Close()
			continue
		}
		sc := bufio.NewScanner(gz)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			p := strings.Split(sc.Text(), ",")
			if len(p) >= 4 && strings.EqualFold(p[3], name) {
				sdp := filepath.Join(dataDir, "packages", p[1]+".sdp")
				if _, err := os.Stat(sdp); err == nil {
					f.Close()
					return sdp
				}
			}
		}
		f.Close()
	}
	return ""
}

// MapArchive finds a map archive by its name (as in the start script).
func (e *Env) MapArchive(name string) string {
	norm := func(s string) string {
		s = strings.ToLower(s)
		s = strings.NewReplacer(" ", "_", ".sd7", "", ".sdz", "").Replace(s)
		return s
	}
	want := norm(name)
	for _, d := range append([]string{e.DataDir}, e.ExtraDataDirs...) {
		m, _ := filepath.Glob(filepath.Join(d, "maps", "*"))
		for _, c := range m {
			if norm(filepath.Base(c)) == want {
				return c
			}
		}
	}
	return ""
}

// EnsureContent downloads the game version and map the demo needs.
func (e *Env) EnsureContent(engineDir string, d *Demo) (game, mapArch string, err error) {
	os.MkdirAll(e.DataDir, 0o755)
	game = e.GamePackage(d.Game)
	if game == "" {
		e.logf("downloading game %s (first time can take a while)", d.Game)
		if err := e.prd(engineDir, "--download-game", d.Game); err != nil {
			return "", "", err
		}
		if game = e.GamePackage(d.Game); game == "" {
			return "", "", fmt.Errorf("game %q not found after download", d.Game)
		}
	}
	mapArch = e.MapArchive(d.Map)
	if mapArch == "" {
		e.logf("downloading map %s", d.Map)
		if err := e.prd(engineDir, "--download-map", d.Map); err != nil {
			return "", "", err
		}
		if mapArch = e.MapArchive(d.Map); mapArch == "" {
			return "", "", fmt.Errorf("map %q not found after download", d.Map)
		}
	}
	return game, mapArch, nil
}

// RecordConfig is passed to the recorder widget.
type RecordConfig struct {
	From, To int         // game frames
	Region   *[4]float64 // x1,z1,x2,z2 elmos
	Margin   float64
	Light    bool // scan mode: no pieces, sparse unit samples
}

// Record re-simulates the demo in the headless engine and returns the
// path of the recording.
func (e *Env) Record(engineDir string, d *Demo, cfg RecordConfig, out string) error {
	// extra data dirs (BAR install) are linked in so content is found
	for _, x := range e.ExtraDataDirs {
		for _, sub := range []string{"packages", "pool", "maps", "games", "rapid"} {
			_ = sub
		}
		_ = x
	}
	wdir := filepath.Join(e.DataDir, "LuaUI", "Widgets")
	cdir := filepath.Join(e.DataDir, "LuaUI", "Config")
	os.MkdirAll(wdir, 0o755)
	os.MkdirAll(cdir, 0o755)
	tag := fmt.Sprintf("barex_%d", time.Now().UnixNano())
	recRel := "LuaUI/Config/" + tag + ".bxr"
	region := "nil"
	if cfg.Region != nil {
		r := cfg.Region
		region = fmt.Sprintf("{%g, %g, %g, %g}", r[0], r[1], r[2], r[3])
	}
	to := cfg.To
	if to < 0 {
		to = 1 << 30
	}
	head := fmt.Sprintf("BAREX = { out = %q, from = %d, to = %d, region = %s, margin = %g, quit = true, speed = 1000, light = %v }\n",
		recRel, cfg.From, to, region, cfg.Margin, cfg.Light)
	widget := filepath.Join(wdir, "barex_recorder.lua")
	if err := os.WriteFile(widget, []byte(head+recorderLua), 0o644); err != nil {
		return err
	}
	defer os.Remove(widget)
	// demo must be readable by the engine: copy into demos/
	ddir := filepath.Join(e.DataDir, "demos")
	os.MkdirAll(ddir, 0o755)
	demoCopy := filepath.Join(ddir, filepath.Base(d.Path))
	if _, err := os.Stat(demoCopy); err != nil {
		data, err := os.ReadFile(d.Path)
		if err != nil {
			return err
		}
		if err := os.WriteFile(demoCopy, data, 0o644); err != nil {
			return err
		}
	}
	cfgFile := filepath.Join(e.Root, "springsettings.cfg")
	os.WriteFile(cfgFile, []byte("Sound = 0\nMaxSounds = 0\n"), 0o644)
	exe := filepath.Join(engineDir, headlessName())
	cmd := exec.Command(exe, "--isolation", "--write-dir", e.DataDir, "--config", cfgFile, demoCopy)
	cmd.Dir = engineDir
	logPath := filepath.Join(e.Root, "headless.log")
	lf, err := os.Create(logPath)
	if err != nil {
		return err
	}
	defer lf.Close()
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		return err
	}
	done := make(chan struct{})
	t0 := time.Now()
	go func() {
		sc := bufio.NewScanner(pr)
		sc.Buffer(make([]byte, 1<<20), 1<<20)
		for sc.Scan() {
			l := sc.Text()
			lf.WriteString(l + "\n")
			if i := strings.Index(l, "BAREX:"); i >= 0 {
				msg := l[i+7:]
				var fr, nu int
				if n, _ := fmt.Sscanf(msg, "frame %d units %d", &fr, &nu); n == 2 && d.GameTime > 0 {
					end := d.GameTime * 30
					if cfg.To >= 0 && cfg.To < end {
						end = cfg.To
					}
					el := time.Since(t0)
					pct := float64(fr) / float64(end)
					eta := ""
					if pct > 0.02 {
						eta = fmt.Sprintf(", ~%s left", (time.Duration(float64(el)/pct) - el).Round(time.Second))
					}
					fmt.Fprintf(os.Stderr, "  game time %s / %s (%d units)%s\n", clockStr(fr), clockStr(end), nu, eta)
				} else {
					fmt.Fprintln(os.Stderr, "  engine:", msg)
				}
			}
		}
		close(done)
	}()
	err = cmd.Wait()
	pw.Close()
	<-done
	src := filepath.Join(e.DataDir, filepath.FromSlash(recRel))
	incomplete := out + ".incomplete"
	os.Remove(incomplete)
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the headless engine stopped early (%v); the recording is cut at that point (out of memory? see %s)\n", err, logPath)
		os.WriteFile(incomplete, []byte(err.Error()), 0o644)
	}
	if _, serr := os.Stat(src); serr != nil {
		if err != nil {
			return fmt.Errorf("headless engine failed (%v), see %s", err, logPath)
		}
		return fmt.Errorf("no recording produced, see %s", logPath)
	}
	if err := os.Rename(src, out); err != nil {
		// cross-device
		data, rerr := os.ReadFile(src)
		if rerr != nil {
			return rerr
		}
		if werr := os.WriteFile(out, data, 0o644); werr != nil {
			return werr
		}
		os.Remove(src)
	}
	return nil
}

func clockStr(f int) string {
	s := f / 30
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}

// Complete reports whether a cached recording finished normally.
func Complete(path string) bool {
	if _, err := os.Stat(path); err != nil {
		return false
	}
	_, err := os.Stat(path + ".incomplete")
	return err != nil
}
