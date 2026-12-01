// Package blender runs the embedded Python builder inside Blender.
package blender

import (
	_ "embed"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

//go:embed builder.py
var builderPy []byte

// Runner invokes Blender in background mode.
type Runner struct {
	// Exe is the blender executable, or a Python interpreter that has the
	// `bpy` module installed (detected by name containing "python").
	Exe     string
	Verbose bool
	script  string
}

// Find locates a Blender executable.
func Find(explicit string) (string, error) {
	if explicit != "" {
		return explicit, nil
	}
	if p := os.Getenv("BLENDER"); p != "" {
		return p, nil
	}
	if p, err := exec.LookPath("blender"); err == nil {
		return p, nil
	}
	var cands []string
	switch runtime.GOOS {
	case "windows":
		pf := os.Getenv("ProgramFiles")
		m, _ := filepath.Glob(filepath.Join(pf, "Blender Foundation", "Blender*", "blender.exe"))
		cands = append(cands, m...)
	case "darwin":
		cands = append(cands, "/Applications/Blender.app/Contents/MacOS/Blender")
	default:
		cands = append(cands, "/usr/bin/blender", "/snap/bin/blender", "/opt/blender/blender")
		m, _ := filepath.Glob("/opt/blender*/blender")
		cands = append(cands, m...)
	}
	for i := len(cands) - 1; i >= 0; i-- {
		if _, err := os.Stat(cands[i]); err == nil {
			return cands[i], nil
		}
	}
	return "", fmt.Errorf("blender not found: install Blender 4.2+ and put it on PATH, or pass --blender /path/to/blender")
}

func (r *Runner) scriptPath() (string, error) {
	if r.script != "" {
		return r.script, nil
	}
	dir, err := os.MkdirTemp("", "barex-py")
	if err != nil {
		return "", err
	}
	p := filepath.Join(dir, "barex_builder.py")
	if err := os.WriteFile(p, builderPy, 0o644); err != nil {
		return "", err
	}
	r.script = p
	return p, nil
}

// Build runs the builder for the given manifests (one Blender process).
func (r *Runner) Build(manifests ...string) error {
	sp, err := r.scriptPath()
	if err != nil {
		return err
	}
	var cmd *exec.Cmd
	base := strings.ToLower(filepath.Base(r.Exe))
	if strings.Contains(base, "python") {
		args := append([]string{sp, "--"}, manifests...)
		cmd = exec.Command(r.Exe, args...)
	} else {
		args := []string{"--background", "--factory-startup", "--python-exit-code", "3", "--python", sp, "--"}
		args = append(args, manifests...)
		cmd = exec.Command(r.Exe, args...)
	}
	out, err := cmd.CombinedOutput()
	if r.Verbose || err != nil {
		os.Stderr.Write(filterOutput(out, r.Verbose))
	}
	if err != nil {
		return fmt.Errorf("blender failed: %w", err)
	}
	return nil
}

func filterOutput(out []byte, verbose bool) []byte {
	if verbose {
		return out
	}
	// keep only our log lines and errors
	var b strings.Builder
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "[BAR-Extractor]") || strings.Contains(l, "Error") || strings.Contains(l, "Traceback") ||
			strings.HasPrefix(l, "  File") || strings.HasPrefix(l, "    ") {
			b.WriteString(l)
			b.WriteByte('\n')
		}
	}
	return []byte(b.String())
}

// Cleanup removes the temporary script.
func (r *Runner) Cleanup() {
	if r.script != "" {
		os.RemoveAll(filepath.Dir(r.script))
	}
}

//go:embed replay_builder.py
var replayBuilderPy []byte

// RunReplay builds an animated replay scene from a bake manifest on top of
// a map .blend (mapBlend may be empty). Output lines tagged [BAR-Extractor] are
// streamed to stderr as progress.
func (r *Runner) RunReplay(manifest, mapBlend, out string) error {
	dir, err := os.MkdirTemp("", "barex-py")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	sp := filepath.Join(dir, "barex_replay.py")
	if err := os.WriteFile(sp, replayBuilderPy, 0o644); err != nil {
		return err
	}
	if mapBlend == "" {
		mapBlend = "-"
	}
	var cmd *exec.Cmd
	base := strings.ToLower(filepath.Base(r.Exe))
	if strings.Contains(base, "python") {
		cmd = exec.Command(r.Exe, sp, "--", manifest, mapBlend, out)
	} else {
		cmd = exec.Command(r.Exe, "--background", "--factory-startup", "--python-exit-code", "3", "--python", sp, "--", manifest, mapBlend, out)
	}
	return streamCmd(cmd, r.Verbose)
}

func streamCmd(cmd *exec.Cmd, verbose bool) error {
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return err
	}
	pw.Close()
	var tail []string
	buf := make([]byte, 0, 4096)
	chunk := make([]byte, 4096)
	emit := func(l string) {
		tail = append(tail, l)
		if len(tail) > 60 {
			tail = tail[1:]
		}
		if verbose || strings.Contains(l, "[BAR-Extractor]") {
			fmt.Fprintln(os.Stderr, l)
		}
	}
	for {
		n, rerr := pr.Read(chunk)
		buf = append(buf, chunk[:n]...)
		for {
			i := strings.IndexByte(string(buf), '\n')
			if i < 0 {
				break
			}
			emit(string(buf[:i]))
			buf = buf[i+1:]
		}
		if rerr != nil {
			break
		}
	}
	if len(buf) > 0 {
		emit(string(buf))
	}
	pr.Close()
	if err := cmd.Wait(); err != nil {
		if !verbose {
			fmt.Fprintln(os.Stderr, strings.Join(tail, "\n"))
		}
		return fmt.Errorf("blender failed: %w", err)
	}
	return nil
}

//go:embed camera_export.py
var cameraExportPy []byte

// ExportCamera samples a camera of a baked replay scene for every output
// image of a game-rendered video (see replay.VideoConfig).
func (r *Runner) ExportCamera(blend, out string, from, to, steps, width, height int, camera string) error {
	dir, err := os.MkdirTemp("", "barex-py")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	sp := filepath.Join(dir, "barex_camera.py")
	if err := os.WriteFile(sp, cameraExportPy, 0o644); err != nil {
		return err
	}
	args := []string{out, fmt.Sprint(from), fmt.Sprint(to), fmt.Sprint(steps), fmt.Sprint(width), fmt.Sprint(height), camera}
	var cmd *exec.Cmd
	if strings.Contains(strings.ToLower(filepath.Base(r.Exe)), "python") {
		// bpy module: open the file from inside the script
		wrap := filepath.Join(dir, "wrap.py")
		os.WriteFile(wrap, []byte(fmt.Sprintf("import bpy, runpy, sys\nbpy.ops.wm.open_mainfile(filepath=%q)\nsys.argv = ['x', '--'] + %s\nrunpy.run_path(%q)\n", blend, pyList(args), sp)), 0o644)
		cmd = exec.Command(r.Exe, wrap)
	} else {
		cmd = exec.Command(r.Exe, append([]string{"--background", "--factory-startup", blend, "--python-exit-code", "3", "--python", sp, "--"}, args...)...)
	}
	return streamCmd(cmd, r.Verbose)
}

func pyList(a []string) string {
	q := make([]string, len(a))
	for i, s := range a {
		q[i] = fmt.Sprintf("%q", s)
	}
	return "[" + strings.Join(q, ", ") + "]"
}
