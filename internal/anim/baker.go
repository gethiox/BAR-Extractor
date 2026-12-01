// Package anim bakes BAR unit script animations (COB bytecode and Lua
// unit scripts) into keyframed armature actions.
package anim

import (
	"fmt"
	"log"
	"math"
	"strings"
	"sync"

	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/luax"
	"github.com/gethiox/BAR-Extractor/internal/scene"
	"github.com/gethiox/BAR-Extractor/internal/unitexport"
)

type Options struct {
	Seconds    float64
	AimHeading float64
	AimPitch   float64
	Scale      float64
	Verbose    bool
}

type Baker struct {
	g   *game.Game
	opt Options

	mu    sync.Mutex
	cobs  map[string]*CobFile
	cache map[string]*bakeCache
}

type bakeCache struct {
	once sync.Once
	res  []rawAction
	hid  map[int]bool
	err  error
}

func NewBaker(g *game.Game, opt Options) *Baker {
	if opt.Seconds <= 0 {
		opt.Seconds = 6
	}
	return &Baker{g: g, opt: opt, cobs: map[string]*CobFile{}, cache: map[string]*bakeCache{}}
}

// Script is the common interface of COB and Lua unit script hosts.
type Script interface {
	// Call invokes a callin; done (optional) receives the return value
	// once the callin's thread completes.
	Call(name string, args []float64, done func(ret float64))
	Has(name string) bool
	Tick()
	Values() *UnitValues
}

// frameState is one recorded frame.
type frameState struct {
	pos   [][3]float64 // pos - offset
	rot   [][3]float64
	scale []float64
	vis   []bool
}

type rawAction struct {
	name   string
	frames []frameState
	cyclic bool
	// loopFrom: first frame index used when searching for a loop
	loopFrom int
	mode     string // loop | split | once
}

func (b *Baker) cobFile(path string) (*CobFile, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if f, ok := b.cobs[path]; ok {
		return f, nil
	}
	data, err := b.g.FS.Read(path)
	if err != nil {
		return nil, err
	}
	f, err := ParseCob(path, data)
	if err != nil {
		return nil, err
	}
	b.cobs[path] = f
	return f, nil
}

func (b *Baker) newScript(u *game.UnitDef, m *unitexport.Model) (Script, *Animator, error) {
	offs := make([][3]float64, len(m.Pieces))
	names := make([]string, len(m.Pieces))
	for i, p := range m.Pieces {
		offs[i] = p.Offset
		names[i] = strings.ToLower(p.Name)
	}
	a := NewAnimator(offs)
	vals := &UnitValues{
		MaxSpeed: u.Speed / GameSpeed,
		Accel:    u.Raw.Num("maxacc", 0),
		Decel:    u.Raw.Num("maxdec", 0),
		Radius:   math.Max(m.Radius, 1),
	}
	switch {
	case strings.HasSuffix(u.Script, ".cob"):
		f, err := b.cobFile(u.Script)
		if err != nil {
			return nil, nil, err
		}
		ci := NewCobInstance(f, a, names, vals)
		return &cobScript{ci: ci}, a, nil
	case strings.HasSuffix(u.Script, ".lua"):
		ls, err := newLusScript(b.g, u, a, names, vals)
		if err != nil {
			return nil, nil, err
		}
		return ls, a, nil
	}
	return nil, nil, fmt.Errorf("unsupported script %q", u.Script)
}

// cobScript adapts CobInstance to Script.
type cobScript struct{ ci *CobInstance }

func (c *cobScript) Call(name string, args []float64, done func(float64)) {
	ia := make([]int32, len(args))
	for i, v := range args {
		ia[i] = int32(v)
	}
	var cb func(int)
	if done != nil {
		cb = func(r int) { done(float64(r)) }
	}
	c.ci.Call(name, ia, cb)
}
func (c *cobScript) Has(name string) bool { return c.ci.HasFunc(name) }
func (c *cobScript) Tick() {
	c.ci.Values.Step()
	c.ci.Eng.Tick()
	c.ci.Anim.Tick()
}
func (c *cobScript) Values() *UnitValues { return c.ci.Values }

func snapshot(a *Animator) frameState {
	n := len(a.Pieces)
	f := frameState{pos: make([][3]float64, n), rot: make([][3]float64, n), scale: make([]float64, n), vis: make([]bool, n)}
	for i, p := range a.Pieces {
		for k := 0; k < 3; k++ {
			f.pos[i][k] = p.Pos[k] - p.Offset[k]
		}
		f.rot[i] = p.Rot
		f.scale[i] = p.Scale
		f.vis[i] = p.Visible
	}
	return f
}

// scenario describes one baked action.
type scenario struct {
	name     string
	setup    func(s Script, run func(n int)) // brings unit into start state
	trigger  func(s Script)
	frames   int
	loopFrom int // >=0 enables loop detection from this frame
	// mode: "loop" = cyclic action only (falls back to the full
	// recording), "split" = transition action plus "<name>_loop" if a
	// moving loop exists after loopFrom, "once" = trimmed one-shot.
	mode string
}

func weaponFuncs(i int) (aim, fire, shot, endBurst string, legacy [2]string) {
	n := fmt.Sprint(i)
	aim, fire, shot, endBurst = "AimWeapon"+n, "FireWeapon"+n, "Shot"+n, "EndBurst"+n
	switch i {
	case 1:
		legacy = [2]string{"AimPrimary", "FirePrimary"}
	case 2:
		legacy = [2]string{"AimSecondary", "FireSecondary"}
	case 3:
		legacy = [2]string{"AimTertiary", "FireTertiary"}
	}
	return
}

func maxReloadMs(u *game.UnitDef) float64 {
	best := 0.0
	wd := u.Raw.Sub("weapondefs")
	for _, k := range wd.Keys() {
		best = math.Max(best, wd.Sub(k).Num("reloadtime", 0))
	}
	return best * 1000
}

// Bake runs all scenarios for a unit.
func (b *Baker) Bake(u *game.UnitDef, m *unitexport.Model) (*unitexport.AnimResult, error) {
	if u.Script == "" {
		return nil, nil
	}
	b.mu.Lock()
	bc, ok := b.cache[u.Name]
	if !ok {
		bc = &bakeCache{}
		b.cache[u.Name] = bc
	}
	b.mu.Unlock()
	bc.once.Do(func() {
		bc.res, bc.hid, bc.err = b.bakeRaw(u, m)
	})
	if bc.err != nil {
		return nil, bc.err
	}
	return b.toActions(u, m, bc.res, bc.hid), nil
}

func (b *Baker) bakeRaw(u *game.UnitDef, m *unitexport.Model) (res []rawAction, hidden map[int]bool, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("script crashed: %v", r)
		}
	}()
	probe, _, err := b.newScript(u, m)
	if err != nil {
		return nil, nil, err
	}
	fps := GameSpeed
	S := int(b.opt.Seconds * float64(fps))
	loopLen := max(S, 10*fps)
	mobile := u.Speed > 0 || u.CanFly
	reload := maxReloadMs(u)
	h := float64(int(b.opt.AimHeading / 360 * 65536))
	p := float64(int(b.opt.AimPitch / 360 * 65536))

	// base state: Create(), engine-like follow-up callins, warm up.
	base := func(activate bool) func(s Script, run func(int)) {
		return func(s Script, run func(int)) {
			s.Call("Create", nil, nil)
			s.Call("SetMaxReloadTime", []float64{reload}, nil)
			if activate {
				s.Values().Activated = true
				s.Call("Activate", nil, nil)
			}
			b.resourceCallins(u, s)
			if mobile && s.Has("StopMoving") {
				s.Call("StopMoving", nil, nil)
			}
			// long warm-up: spinners (extractors, turbines) accelerate slowly
			run(10 * fps)
		}
	}
	activeIdle := u.Activate

	var scs []scenario
	scs = append(scs, scenario{name: "idle", setup: base(activeIdle), trigger: func(Script) {}, frames: loopLen, loopFrom: 0, mode: "loop"})
	if mobile && probe.Has("StartMoving") {
		scs = append(scs, scenario{name: "move", setup: base(activeIdle), trigger: func(s Script) {
			s.Values().TargetSpeed = s.Values().MaxSpeed
			s.Call("StartMoving", []float64{0}, nil)
			for _, r := range []string{"MoveRate1", "MoveRate2"} {
				if s.Has(r) {
					s.Call(r, nil, nil)
				}
			}
		}, frames: loopLen, loopFrom: 3 * fps, mode: "loop"})
		if probe.Has("StopMoving") {
			scs = append(scs, scenario{name: "move_stop", setup: func(s Script, run func(int)) {
				base(activeIdle)(s, run)
				s.Values().TargetSpeed = s.Values().MaxSpeed
				s.Call("StartMoving", []float64{0}, nil)
				run(3 * fps)
			}, trigger: func(s Script) {
				s.Values().TargetSpeed = 0
				s.Call("StopMoving", nil, nil)
			}, frames: 2 * fps, loopFrom: -1, mode: "once"})
		}
	}
	if probe.Has("Activate") {
		scs = append(scs, scenario{name: "activate", setup: base(false), trigger: func(s Script) {
			s.Values().Activated = true
			s.Call("Activate", nil, nil)
		}, frames: 15 * fps, loopFrom: 3 * fps, mode: "split"})
	}
	if probe.Has("Deactivate") {
		scs = append(scs, scenario{name: "deactivate", setup: func(s Script, run func(int)) {
			base(false)(s, run)
			s.Values().Activated = true
			s.Call("Activate", nil, nil)
			run(4 * fps)
		}, trigger: func(s Script) {
			s.Values().Activated = false
			s.Call("Deactivate", nil, nil)
		}, frames: 4 * fps, loopFrom: -1, mode: "once"})
	}
	if probe.Has("StartBuilding") && (u.IsBuilder || u.IsFactory) {
		scs = append(scs, scenario{name: "build", setup: base(activeIdle), trigger: func(s Script) {
			if u.IsFactory {
				s.Values().Activated = true
				s.Call("Activate", nil, nil)
				s.Call("StartBuilding", nil, nil)
			} else {
				s.Call("StartBuilding", []float64{h, 0}, nil)
			}
		}, frames: loopLen, loopFrom: 2 * fps, mode: "split"})
		if probe.Has("StopBuilding") {
			scs = append(scs, scenario{name: "build_stop", setup: func(s Script, run func(int)) {
				base(activeIdle)(s, run)
				if u.IsFactory {
					s.Values().Activated = true
					s.Call("Activate", nil, nil)
					s.Call("StartBuilding", nil, nil)
				} else {
					s.Call("StartBuilding", []float64{h, 0}, nil)
				}
				run(3 * fps)
			}, trigger: func(s Script) {
				s.Call("StopBuilding", nil, nil)
				if u.IsFactory {
					s.Values().Activated = false
					s.Call("Deactivate", nil, nil)
				}
			}, frames: 4 * fps, loopFrom: -1, mode: "once"})
		}
	}
	nw := max(u.NumWeapons, 0)
	for i := 1; i <= nw && i <= 32; i++ {
		aim, fire, shot, endBurst, legacy := weaponFuncs(i)
		if !probe.Has(aim) && probe.Has(legacy[0]) {
			aim, fire = legacy[0], legacy[1]
		}
		if !probe.Has(aim) && !probe.Has(fire) && !probe.Has(shot) {
			continue
		}
		aimF, fireF, shotF, endF := aim, fire, shot, endBurst
		scs = append(scs, scenario{name: fmt.Sprintf("weapon%d", i), setup: base(activeIdle), trigger: func(s Script) {
			fired := false
			doFire := func(float64) {
				if fired {
					return
				}
				fired = true
				s.Call(fireF, nil, nil)
				s.Call(shotF, []float64{0}, nil)
				s.Call(endF, nil, nil)
			}
			if s.Has(aimF) {
				s.Call(aimF, []float64{h, p}, doFire)
			} else {
				doFire(1)
			}
		}, frames: S, loopFrom: -1, mode: "once"})
	}

	for _, sc := range scs {
		s, a, err := b.newScript(u, m)
		if err != nil {
			return nil, nil, err
		}
		run := func(n int) {
			for i := 0; i < n; i++ {
				s.Tick()
			}
		}
		sc.setup(s, run)
		if hidden == nil {
			hidden = map[int]bool{}
			for i, ps := range a.Pieces {
				if !ps.Visible {
					hidden[i] = true
				}
			}
		}
		sc.trigger(s)
		ra := rawAction{name: sc.name, loopFrom: sc.loopFrom, mode: sc.mode}
		ra.frames = append(ra.frames, snapshot(a))
		for i := 0; i < sc.frames; i++ {
			s.Tick()
			ra.frames = append(ra.frames, snapshot(a))
		}
		res = append(res, ra)
		if cs, ok := s.(*cobScript); ok && cs.ci.Eng.errors > 0 && b.opt.Verbose {
			log.Printf("%s: %s: %d script thread errors", u.Name, sc.name, cs.ci.Eng.errors)
		}
		if ls, ok := s.(*lusScript); ok {
			ls.L.Close()
		}
	}
	return res, hidden, nil
}

// ---------------------------------------------------------------- keys

type channel struct {
	piece int
	kind  int // 0 loc, 1 rot, 2 scale, 3 vis
	axis  int
}

func (b *Baker) channelValue(f frameState, c channel) float64 {
	s := b.opt.Scale
	switch c.kind {
	case 0:
		d := f.pos[c.piece]
		switch c.axis { // Blender: (x, -z, y)
		case 0:
			return d[0] * s
		case 1:
			return -d[2] * s
		default:
			return d[1] * s
		}
	case 1:
		r := f.rot[c.piece]
		switch c.axis { // Blender YXZ euler: (rx, -rz, ry)
		case 0:
			return r[0]
		case 1:
			return -r[2]
		default:
			return r[1]
		}
	case 2:
		return f.scale[c.piece]
	default:
		if f.vis[c.piece] {
			return 1
		}
		return 0
	}
}

func restValue(c channel) float64 {
	if c.kind >= 2 {
		return 1
	}
	return 0
}

func angDiff(a, b float64) float64 {
	d := math.Mod(a-b, twoPi)
	if d > math.Pi {
		d -= twoPi
	} else if d < -math.Pi {
		d += twoPi
	}
	return math.Abs(d)
}

func (b *Baker) toActions(u *game.UnitDef, m *unitexport.Model, raws []rawAction, hidden map[int]bool) *unitexport.AnimResult {
	res := &unitexport.AnimResult{HiddenAtRest: hidden, VisPieces: map[int]bool{}}
	np := len(m.Pieces)
	// union of animated channels over all actions
	used := map[channel]bool{}
	for _, ra := range raws {
		for p := 0; p < np; p++ {
			for kind := 0; kind < 4; kind++ {
				axes := 3
				if kind >= 2 {
					axes = 1
				}
				for ax := 0; ax < axes; ax++ {
					c := channel{p, kind, ax}
					if used[c] {
						continue
					}
					rv := restValue(c)
					for _, f := range ra.frames {
						v := b.channelValue(f, c)
						d := math.Abs(v - rv)
						if kind == 1 {
							d = angDiff(v, rv)
						}
						if d > 1e-6 {
							used[c] = true
							break
						}
					}
				}
			}
		}
	}
	for c := range used {
		if c.kind == 3 {
			res.VisPieces[c.piece] = true
		}
	}
	var chList []channel
	for p := 0; p < np; p++ {
		for kind := 0; kind < 4; kind++ {
			axes := 3
			if kind >= 2 {
				axes = 1
			}
			for ax := 0; ax < axes; ax++ {
				if c := (channel{p, kind, ax}); used[c] {
					chList = append(chList, c)
				}
			}
		}
	}
	if len(chList) == 0 {
		return res
	}
	for _, ra := range raws {
		vals := make([][]float64, len(chList))
		for ci, c := range chList {
			v := make([]float64, len(ra.frames))
			for i, f := range ra.frames {
				v[i] = b.channelValue(f, c)
			}
			if c.kind == 1 {
				v = unwrap(v)
			}
			vals[ci] = v
		}
		n := len(ra.frames)
		// periods: try a few loop start points (slow spin-ups need longer)
		periods := make([]int, len(chList))
		allPeriodic := false
		moving := false
		if ra.loopFrom >= 0 {
			for _, from := range []int{ra.loopFrom, ra.loopFrom * 2, ra.loopFrom * 3} {
				if from >= n*2/3 || (from == 0 && ra.loopFrom != 0) {
					continue
				}
				ok, mv := true, false
				for ci := range chList {
					periods[ci] = findPeriod(vals[ci], from, false)
					if periods[ci] < 0 {
						ok = false
						break
					}
					if periods[ci] > 0 {
						mv = true
					}
				}
				if ok {
					allPeriodic, moving = true, mv
					ra.loopFrom = from
					break
				}
			}
		}
		switch ra.mode {
		case "loop":
			if allPeriodic {
				res.Actions = append(res.Actions, b.makeAction(u, m, ra.name, chList, vals, ra.loopFrom, periods, true))
			} else {
				res.Actions = append(res.Actions, b.makeAction(u, m, ra.name, chList, vals, 0, nil, false))
			}
		case "split":
			endT := lastChange(vals, chList, n)
			if allPeriodic && moving {
				endT = min(n-1, max(endT, ra.loopFrom))
				res.Actions = append(res.Actions, b.makeActionRange(u, m, ra.name, chList, vals, 0, min(endT, ra.loopFrom)))
				res.Actions = append(res.Actions, b.makeAction(u, m, ra.name+"_loop", chList, vals, ra.loopFrom, periods, true))
			} else {
				res.Actions = append(res.Actions, b.makeActionRange(u, m, ra.name, chList, vals, 0, endT))
			}
		default:
			res.Actions = append(res.Actions, b.makeActionRange(u, m, ra.name, chList, vals, 0, lastChange(vals, chList, n)))
		}
	}
	if b.opt.Verbose {
		var names []string
		for _, a := range res.Actions {
			c := ""
			if a.Cyclic {
				c = "*"
			}
			names = append(names, fmt.Sprintf("%s%s(%d)", strings.TrimPrefix(a.Name, u.Name+"|"), c, a.FrameEnd))
		}
		log.Printf("%s: actions %s", u.Name, strings.Join(names, " "))
	}
	return res
}

// findPeriod returns the smallest period P (frames) such that, from frame
// `from` to the end of the recording, v[t+P] - v[t] is constant (a plain
// loop when the constant is 0, a loop with offset for continuous spins).
// Returns 0 for constant signals and -1 if no period was found.
func findPeriod(v []float64, from int, _ bool) int {
	n := len(v)
	if from >= n-2 {
		return -1
	}
	constant := true
	for i := from + 1; i < n; i++ {
		if math.Abs(v[i]-v[from]) > 1e-7 {
			constant = false
			break
		}
	}
	if constant {
		return 0
	}
	eps := 2e-3
	span := n - from
	for p := 1; p <= span*2/3; p++ {
		delta := v[from+p] - v[from]
		ok := true
		for t := from; t+p < n; t++ {
			if math.Abs(v[t+p]-v[t]-delta) > eps {
				ok = false
				break
			}
		}
		if ok {
			return p
		}
	}
	return -1
}

func unwrap(v []float64) []float64 {
	out := make([]float64, len(v))
	if len(v) == 0 {
		return out
	}
	first := v[0]
	if first > math.Pi {
		first -= twoPi
	}
	out[0] = first
	for i := 1; i < len(v); i++ {
		d := v[i] - v[i-1]
		d = math.Mod(d+math.Pi, twoPi)
		if d < 0 {
			d += twoPi
		}
		d -= math.Pi
		out[i] = out[i-1] + d
	}
	return out
}

// simplify returns (frame,value) pairs (1-based frames) keeping only keys
// needed to reproduce the piecewise-linear signal within eps.
func simplify(v []float64, eps float64) []float32 {
	n := len(v)
	if n == 0 {
		return nil
	}
	keep := make([]bool, n)
	keep[0], keep[n-1] = true, true
	var rdp func(a, b int)
	rdp = func(a, b int) {
		if b <= a+1 {
			return
		}
		worst, wi := 0.0, -1
		for i := a + 1; i < b; i++ {
			t := float64(i-a) / float64(b-a)
			lin := v[a] + (v[b]-v[a])*t
			if d := math.Abs(v[i] - lin); d > worst {
				worst, wi = d, i
			}
		}
		if worst > eps {
			keep[wi] = true
			rdp(a, wi)
			rdp(wi, b)
		}
	}
	rdp(0, n-1)
	var out []float32
	allSame := true
	for i := 1; i < n; i++ {
		if math.Abs(v[i]-v[0]) > eps {
			allSame = false
			break
		}
	}
	if allSame {
		return []float32{1, float32(v[0])}
	}
	for i := 0; i < n; i++ {
		if keep[i] {
			out = append(out, float32(i+1), float32(v[i]))
		}
	}
	return out
}

// stepKeys emits keys only where a constant signal changes.
func stepKeys(v []float64) []float32 {
	var out []float32
	for i := range v {
		if i == 0 || v[i] != v[i-1] {
			out = append(out, float32(i+1), float32(v[i]))
		}
	}
	return out
}

var _ = luax.Table{}

// lastChange returns the last frame index (plus a small tail) where any
// channel still changes; trailing static frames are trimmed.
func lastChange(vals [][]float64, chs []channel, n int) int {
	last := 1
	for ci, v := range vals {
		for i := n - 1; i > last; i-- {
			d := math.Abs(v[i] - v[i-1])
			if chs[ci].kind == 1 {
				d = angDiff(v[i], v[i-1])
			}
			if d > 1e-7 {
				last = i
				break
			}
		}
	}
	return min(n-1, last+3)
}

func (b *Baker) curvesFor(m *unitexport.Model, c channel, vals []float64, act *scene.Action) {
	var keys []float32
	interp := "LINEAR"
	if c.kind == 3 {
		interp = "CONSTANT"
		keys = stepKeys(vals)
	} else {
		keys = simplify(vals, 1e-5)
	}
	bone := m.Pieces[c.piece].Name
	offset := act.Cyclic && len(vals) > 1 && math.Abs(vals[len(vals)-1]-vals[0]) > 1e-6
	switch c.kind {
	case 0:
		act.Curves = append(act.Curves, scene.Curve{Bone: bone, Path: "location", Index: c.axis, Interp: interp, KeysRaw: keys, CycleOffset: offset})
	case 1:
		act.Curves = append(act.Curves, scene.Curve{Bone: bone, Path: "rotation_euler", Index: c.axis, Interp: interp, KeysRaw: keys, CycleOffset: offset})
	case 2, 3:
		if c.kind == 3 {
			bone += ".vis"
		}
		for ax := 0; ax < 3; ax++ {
			act.Curves = append(act.Curves, scene.Curve{Bone: bone, Path: "scale", Index: ax, Interp: interp, KeysRaw: keys})
		}
	}
}

// makeActionRange keys frames [lo, hi] (non-cyclic).
func (b *Baker) makeActionRange(u *game.UnitDef, m *unitexport.Model, name string, chs []channel, vals [][]float64, lo, hi int) scene.Action {
	act := scene.Action{Name: u.Name + "|" + name, FrameStart: 1, FrameEnd: hi - lo + 1}
	for ci, c := range chs {
		b.curvesFor(m, c, vals[ci][lo:hi+1], &act)
	}
	return act
}

// makeAction keys one loop period per channel starting at `from`.
func (b *Baker) makeAction(u *game.UnitDef, m *unitexport.Model, name string, chs []channel, vals [][]float64, from int, periods []int, cyclic bool) scene.Action {
	if !cyclic {
		return b.makeActionRange(u, m, name, chs, vals, 0, len(vals[0])-1)
	}
	maxP := 1
	for _, p := range periods {
		maxP = max(maxP, p)
	}
	act := scene.Action{Name: u.Name + "|" + name, FrameStart: 1, FrameEnd: maxP + 1, Cyclic: true}
	for ci, c := range chs {
		p := periods[ci]
		b.curvesFor(m, c, vals[ci][from:from+p+1], &act)
	}
	return act
}

// resourceCallins mimics the engine's periodic resource callins
// (ExtractionRateChanged, WindChanged, tidal) that drive the spinning of
// metal extractors and generators.
func (b *Baker) resourceCallins(u *game.UnitDef, s Script) {
	if !s.Has("SetSpeed") {
		if u.Raw.Num("extractsmetal", 0) > 0 && s.Values().Activated && s.Has("Go") {
			s.Call("Go", nil, nil)
		}
		return
	}
	switch {
	case u.Raw.Num("extractsmetal", 0) > 0:
		// typical extraction (~2 metal/s): engine passes int(speed*500)
		s.Call("SetSpeed", []float64{1000}, nil)
		if s.Values().Activated && s.Has("Go") {
			s.Call("Go", nil, nil)
		}
	case u.Raw.Num("windgenerator", 0) > 0:
		s.Call("SetSpeed", []float64{12 * 3000}, nil)
		s.Call("SetDirection", []float64{0, 12 * 3000}, nil)
	case u.Raw.Num("tidalgenerator", 0) > 0:
		s.Call("SetSpeed", []float64{20 * 3000 * u.Raw.Num("tidalgenerator", 0)}, nil)
	}
}
