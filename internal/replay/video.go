package replay

import (
	_ "embed"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

//go:embed video.lua
var videoLua string

// VideoConfig drives a frame-locked capture of the replay with the real
// game client (BAR's own shaders, particles and lights).
type VideoConfig struct {
	From, To  int // game frames (inclusive)
	FPS       int // 30 or 60 (60 = an interpolated image between sim frames)
	Width     int
	Height    int
	Warm      int      // frames simulated before From so effects are running
	Preset    string   // BAR graphics preset ("ultra"), "" keeps the settings
	Commands  bool     // draw command lines, clicks and player cursors
	Options   []string // extra BAR options "id=value" applied after the preset
	Offscreen bool     // Linux: run under xvfb-run (software or headless GPU)
	// camera: one of
	CamKeys   [][7]float64 // path camera, one key per output image
	CamPlayer int          // >= 0: follow this player's broadcast camera
	CamDelay  int
	Out       string // output .mp4 (or a directory for PNG frames)
	Keep      bool   // keep the PNG frames next to the video
	// interface widgets to switch off (see InterfaceWidgets)
	DisableWidgets []string
}

func luaNum(v float64) string {
	return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%.4f", v), "0"), ".")
}

func (vc *VideoConfig) luaHeader(dir string) string {
	steps := 1
	if vc.FPS >= 60 {
		steps = 2
	}
	var b strings.Builder
	fmt.Fprintf(&b, "BAREXV = { dir = %q, from = %d, to = %d, steps = %d, warm = %d, commands = %v, quit = true, debug = %v", dir, vc.From, vc.To, steps, vc.Warm, vc.Commands, os.Getenv("BAREX_DEBUG") != "")
	if vc.Preset != "" {
		fmt.Fprintf(&b, ", preset = %q", vc.Preset)
	}
	if len(vc.Options) > 0 {
		b.WriteString(", options = {")
		for _, o := range vc.Options {
			k, v, ok := strings.Cut(o, "=")
			if !ok {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			switch {
			case v == "true" || v == "false":
				fmt.Fprintf(&b, " [%q] = %s,", k, v)
			default:
				if f, err := strconv.ParseFloat(v, 64); err == nil {
					fmt.Fprintf(&b, " [%q] = %s,", k, luaNum(f))
				} else {
					fmt.Fprintf(&b, " [%q] = %q,", k, v)
				}
			}
		}
		b.WriteString(" }")
	}
	switch {
	case len(vc.CamKeys) > 0:
		fmt.Fprintf(&b, ", cam = { mode = \"path\", f0 = %d, step = %s, keys = {\n", vc.From, luaNum(1/float64(steps)))
		for _, k := range vc.CamKeys {
			b.WriteString("{")
			for i, v := range k {
				if i > 0 {
					b.WriteString(",")
				}
				b.WriteString(luaNum(v))
			}
			b.WriteString("},\n")
		}
		b.WriteString("} }")
	case vc.CamPlayer >= 0:
		fmt.Fprintf(&b, ", cam = { mode = \"player\", player = %d, delay = %d }", vc.CamPlayer, vc.CamDelay)
	}
	b.WriteString(" }\n")
	return b.String()
}

func clientName() string {
	if runtime.GOOS == "windows" {
		return "spring.exe"
	}
	return "spring"
}

// Video renders the replay window with the game client and encodes it.
func (e *Env) Video(engineDir string, d *Demo, vc VideoConfig) error {
	tag := fmt.Sprintf("barex_%d", time.Now().UnixNano())
	// user widgets may only write below LuaUI/Config
	rel := "LuaUI/Config/" + tag
	frameDir := filepath.Join(e.DataDir, "LuaUI", "Config", tag)
	if err := os.MkdirAll(frameDir, 0o755); err != nil {
		return err
	}
	wdir := filepath.Join(e.DataDir, "LuaUI", "Widgets")
	os.MkdirAll(wdir, 0o755)
	widget := filepath.Join(wdir, "barex_video.lua")
	if err := os.WriteFile(widget, []byte(vc.luaHeader(rel)+videoLua), 0o644); err != nil {
		return err
	}
	defer os.Remove(widget)
	if err := writeWidgetConfig(e.DataDir, vc.DisableWidgets); err != nil {
		return err
	}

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
	cfgFile := filepath.Join(e.Root, "video_settings.cfg")
	settings := fmt.Sprintf("XResolution = %d\nYResolution = %d\nXResolutionWindowed = %d\nYResolutionWindowed = %d\nFullscreen = 0\nWindowBorderless = 1\nWindowPosX = 0\nWindowPosY = 0\nSound = 0\nMaxSounds = 0\nVSync = 0\nEdgeMoveWidth = 0\nWindowedEdgeMove = 0\nFullscreenEdgeMove = 0\nHardwareCursor = 1\n",
		vc.Width, vc.Height, vc.Width, vc.Height)
	if err := os.WriteFile(cfgFile, []byte(settings), 0o644); err != nil {
		return err
	}
	exe := filepath.Join(engineDir, clientName())
	args := []string{"--isolation", "--write-dir", e.DataDir, "--config", cfgFile, "--window", demoCopy}
	var cmd *exec.Cmd
	if vc.Offscreen && runtime.GOOS == "linux" {
		xr, err := exec.LookPath("xvfb-run")
		if err != nil {
			return fmt.Errorf("--offscreen needs xvfb-run (package xvfb)")
		}
		cmd = exec.Command(xr, append([]string{"-a", "-s", fmt.Sprintf("-screen 0 %dx%dx24", vc.Width, vc.Height), exe}, args...)...)
	} else {
		cmd = exec.Command(exe, args...)
	}
	cmd.Dir = engineDir
	logPath := filepath.Join(e.Root, "video.log")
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
	total := (vc.To - vc.From + 1)
	if vc.FPS >= 60 {
		total *= 2
	}
	go func() {
		buf := make([]byte, 0, 1<<16)
		chunk := make([]byte, 1<<14)
		for {
			n, err := pr.Read(chunk)
			buf = append(buf, chunk[:n]...)
			for {
				i := strings.IndexByte(string(buf), '\n')
				if i < 0 {
					break
				}
				l := string(buf[:i])
				buf = buf[i+1:]
				lf.WriteString(l + "\n")
				if j := strings.Index(l, "BAREXV:"); j >= 0 {
					msg := strings.TrimSpace(l[j+7:])
					var img, fr int
					if k, _ := fmt.Sscanf(msg, "image %d (frame %d)", &img, &fr); k == 2 {
						el := time.Since(t0)
						fmt.Fprintf(os.Stderr, "  image %d/%d (%.1fs per image so far)\n", img, total, el.Seconds()/float64(img))
					} else {
						fmt.Fprintln(os.Stderr, "  game:", msg)
					}
				}
			}
			if err != nil {
				break
			}
		}
		close(done)
	}()
	err = cmd.Wait()
	pw.Close()
	<-done
	frames, _ := filepath.Glob(filepath.Join(frameDir, "f*.png"))
	sort.Strings(frames)
	if len(frames) == 0 {
		if err != nil {
			return fmt.Errorf("game client failed (%v), see %s", err, logPath)
		}
		return fmt.Errorf("no frames captured, see %s", logPath)
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: the game client stopped early (%v); encoding %d captured images\n", err, len(frames))
	}
	return encodeVideo(frameDir, vc)
}

func encodeVideo(frameDir string, vc VideoConfig) error {
	out := vc.Out
	if strings.HasSuffix(strings.ToLower(out), ".mp4") || strings.HasSuffix(strings.ToLower(out), ".mkv") || strings.HasSuffix(strings.ToLower(out), ".mov") {
		ff, err := exec.LookPath("ffmpeg")
		if err == nil {
			fps := 30
			if vc.FPS >= 60 {
				fps = 60
			}
			os.MkdirAll(filepath.Dir(out), 0o755)
			cmd := exec.Command(ff, "-y", "-loglevel", "error", "-framerate", fmt.Sprint(fps), "-i", filepath.Join(frameDir, "f%06d.png"),
				"-c:v", "libx264", "-preset", "slow", "-crf", "16", "-pix_fmt", "yuv420p", "-movflags", "+faststart", out)
			if o, err := cmd.CombinedOutput(); err != nil {
				return fmt.Errorf("ffmpeg: %v\n%s", err, o)
			}
			fmt.Fprintln(os.Stderr, "wrote", out)
			if !vc.Keep {
				os.RemoveAll(frameDir)
			} else {
				fmt.Fprintln(os.Stderr, "frames kept in", frameDir)
			}
			return nil
		}
		fmt.Fprintln(os.Stderr, "warning: ffmpeg not found; leaving the PNG frames instead of a video")
		out = strings.TrimSuffix(out, filepath.Ext(out)) + "_frames"
	}
	// PNG sequence output
	os.RemoveAll(out)
	if err := os.Rename(frameDir, out); err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, "frames in", out)
	return nil
}

// CameraExport is what tools/camera export from a baked .blend returns.
type CameraExport struct {
	Keys [][7]float64 `json:"keys"`
}

func ReadCameraExport(path string) ([][7]float64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var ce CameraExport
	if err := json.Unmarshal(data, &ce); err != nil {
		return nil, err
	}
	return ce.Keys, nil
}

// widget files that are graphics/effects (kept on in videos); everything
// else in the game's LuaUI only draws interface and is switched off
var keepWidgetPrefixes = []string{"api_", "gfx_", "map_", "snd_"}
var dropWidgetFiles = map[string]bool{
	"gfx_los_view.lua": true, "gfx_los_colors.lua": true, "gfx_highlightunit_gl4.lua": true,
	"gfx_showbuilderqueue.lua": true, "gfx_selfd_unit_pulse.lua": true, "gfx_norush_timer_gl4.lua": true,
	"gfx_highlight_commander_wrecks.lua": true, "gfx_water_type_overlay_gl4.lua": true,
	"gfx_limit_idle_fps.lua": true, "gfx_sepia_tone.lua": true, "gfx_darken_map.lua": true,
	"map_startbox.lua": true, "map_start_position_suggestions.lua": true, "map_draw_blocker.lua": true,
	"map_auto_mapmark_eraser.lua": true, "gfx_dof.lua": true, "gfx_fog_diaglines_gl4.lua": true,
	"gfx_guishader.lua": true, "gfx_cas.lua": true,
}

// the options widget applies the graphics preset; fonts/flowui are its
// dependencies (it draws nothing while closed)
var keepWidgetFiles = map[string]bool{"gui_options.lua": true, "gui_fonthandler.lua": true, "gui_flowui.lua": true}

var widgetNameRe = regexp.MustCompile(`(?s)GetInfo\s*\(\s*\)\s*return\s*\{.*?\bname\s*=\s*["']([^"']+)["']`)

// InterfaceWidgets lists the names of the game's LuaUI widgets that draw
// interface (to be disabled while capturing). Commands and player cursors
// are drawn by the capture widget itself (BAR's own widgets for them
// animate on wall-clock time).
func InterfaceWidgets(fs interface {
	List(dir, ext string) []string
	Read(p string) ([]byte, error)
}) []string {
	var out []string
	for _, p := range fs.List("luaui/widgets", ".lua") {
		file := strings.ToLower(filepath.Base(p))
		if strings.Contains(strings.TrimPrefix(p, "luaui/widgets/"), "/") {
			continue // helpers in sub folders
		}
		keep := keepWidgetFiles[file]
		for _, pre := range keepWidgetPrefixes {
			if strings.HasPrefix(file, pre) {
				keep = true
			}
		}
		if dropWidgetFiles[file] {
			keep = false
		}
		if keep {
			continue
		}
		data, err := fs.Read(p)
		if err != nil {
			continue
		}
		if m := widgetNameRe.FindSubmatch(data); m != nil {
			out = append(out, string(m[1]))
		}
	}
	return out
}

func writeWidgetConfig(dataDir string, disabled []string) error {
	var b strings.Builder
	b.WriteString("-- written by barex for video capture\nreturn {\n\tallowUserWidgets = true,\n\tdata = {},\n\torder = {\n")
	for _, n := range disabled {
		fmt.Fprintf(&b, "\t\t[%q] = 0,\n", n)
	}
	b.WriteString("\t\t[\"barex video\"] = 12345,\n\t},\n}\n")
	dir := filepath.Join(dataDir, "LuaUI", "Config")
	os.MkdirAll(dir, 0o755)
	return os.WriteFile(filepath.Join(dir, "BYAR.lua"), []byte(b.String()), 0o644)
}
