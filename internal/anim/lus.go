package anim

import (
	_ "embed"
	"fmt"
	"log"
	"math"
	"path"
	"regexp"
	"strconv"
	"strings"

	lua "github.com/yuin/gopher-lua"

	"github.com/gethiox/BAR-Extractor/internal/game"
	"github.com/gethiox/BAR-Extractor/internal/luax"
	"github.com/gethiox/BAR-Extractor/internal/vfs"
)

//go:embed lus_framework.lua
var lusFramework string

// lusHeader mirrors the engine's gamedata/unit_script_header.lua: it is
// prepended to every unit script and include.
const lusHeader = `local unitID = unitID local unitDefID = unitDefID local UnitDef = UnitDefs[unitDefID] ` +
	`local UnitScript = Spring.UnitScript local EmitSfx = UnitScript.EmitSfx local Explode = UnitScript.Explode ` +
	`local GetUnitValue = UnitScript.GetUnitValue local SetUnitValue = UnitScript.SetUnitValue ` +
	`local Hide = UnitScript.Hide local Show = UnitScript.Show local Move = UnitScript.Move local Turn = UnitScript.Turn ` +
	`local Spin = UnitScript.Spin local StopSpin = UnitScript.StopSpin local Scale = UnitScript.Scale ` +
	`local MultiSetPieceVisibility = UnitScript.MultiSetPieceVisibility local MultiMove = UnitScript.MultiMove ` +
	`local MultiTurn = UnitScript.MultiTurn local MultiSpin = UnitScript.MultiSpin local MultiStopSpin = UnitScript.MultiStopSpin ` +
	`local MultiScale = UnitScript.MultiScale local MultiExplode = UnitScript.MultiExplode ` +
	`local StartThread = UnitScript.StartThread local Signal = UnitScript.Signal local SetSignalMask = UnitScript.SetSignalMask ` +
	`local Sleep = UnitScript.Sleep local WaitForMove = UnitScript.WaitForMove local WaitForTurn = UnitScript.WaitForTurn ` +
	`local WaitForScale = UnitScript.WaitForScale local x_axis = 1 local y_axis = 2 local z_axis = 3 `

type lusScript struct {
	L        *lua.LState
	a        *Animator
	vals     *UnitValues
	frame    int
	aimDone  map[int]func(float64)
	unitName string
	errs     int
}

var weaponCallRe = regexp.MustCompile(`^(AimWeapon|FireWeapon|Shot|EndBurst|QueryWeapon|AimFromWeapon|BlockShot|AimShield)(\d+)$`)

func newLusScript(g *game.Game, u *game.UnitDef, a *Animator, names []string, vals *UnitValues) (Script, error) {
	src, err := g.FS.Read(u.Script)
	if err != nil {
		return nil, err
	}
	L := luax.NewState(g.FS)
	s := &lusScript{L: L, a: a, vals: vals, aimDone: map[int]func(float64){}, unitName: u.Name}
	s.install(g.FS, u, names)
	if err := L.DoString(lusFramework); err != nil {
		L.Close()
		return nil, fmt.Errorf("lus framework: %w", err)
	}
	chunk, err := L.LoadString(lusHeader + string(src))
	if err != nil {
		L.Close()
		return nil, fmt.Errorf("%s: %w", u.Script, err)
	}
	env := s.makeEnv(g.FS, names)
	if err := L.CallByParam(lua.P{Fn: L.GetGlobal("barex_create_unit"), NRet: 1, Protect: true},
		env, chunk, lua.LNumber(u.NumWeapons)); err != nil {
		L.Close()
		return nil, fmt.Errorf("%s: %w", u.Script, err)
	}
	L.Pop(1)
	a.OnAnimFinished = func(t AnimType, piece, axis int) {
		switch t {
		case ATurn:
			s.callLua("TurnFinished", lua.LNumber(piece+1), lua.LNumber(axis+1))
		case AMove:
			s.callLua("MoveFinished", lua.LNumber(piece+1), lua.LNumber(axis+1))
		case AScale:
			s.callLua("ScaleFinished", lua.LNumber(piece+1))
		}
	}
	return s, nil
}

func (s *lusScript) callLua(name string, args ...lua.LValue) lua.LValue {
	L := s.L
	all := append([]lua.LValue{lua.LString(name)}, args...)
	if err := L.CallByParam(lua.P{Fn: L.GetGlobal("barex_call"), NRet: 1, Protect: true}, all...); err != nil {
		s.errs++
		if s.errs < 4 {
			log.Printf("%s: lua callin %s: %v", s.unitName, name, firstLine(err.Error()))
		}
		return lua.LNil
	}
	r := L.Get(-1)
	L.Pop(1)
	return r
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}

// Call translates COB-style callins to the Lua unit script API.
func (s *lusScript) Call(name string, args []float64, done func(float64)) {
	if m := weaponCallRe.FindStringSubmatch(name); m != nil {
		w, _ := strconv.Atoi(m[2])
		base := m[1]
		switch base {
		case "AimWeapon":
			h, p := 0.0, 0.0
			if len(args) >= 2 {
				h, p = args[0]*taAng2Rad, args[1]*taAng2Rad
			}
			if done != nil {
				s.aimDone[w] = done
			}
			s.callLua("AimWeapon", lua.LNumber(w), lua.LNumber(h), lua.LNumber(p))
			return
		default:
			r := s.callLua(base, lua.LNumber(w))
			if done != nil {
				done(luaNum(r))
			}
			return
		}
	}
	var la []lua.LValue
	switch name {
	case "StartBuilding":
		for _, v := range args {
			la = append(la, lua.LNumber(v*taAng2Rad))
		}
	case "StartMoving":
		rev := len(args) > 0 && args[0] != 0
		la = append(la, lua.LBool(rev))
	case "SetMaxReloadTime":
		if done != nil {
			done(0)
		}
		return
	default:
		for _, v := range args {
			la = append(la, lua.LNumber(v))
		}
	}
	r := s.callLua(name, la...)
	if done != nil {
		done(luaNum(r))
	}
}

func luaNum(v lua.LValue) float64 {
	switch x := v.(type) {
	case lua.LNumber:
		return float64(x)
	case lua.LBool:
		if x {
			return 1
		}
	}
	return 0
}

func (s *lusScript) Has(name string) bool {
	if m := weaponCallRe.FindStringSubmatch(name); m != nil {
		name = m[1]
	}
	if err := s.L.CallByParam(lua.P{Fn: s.L.GetGlobal("barex_has"), NRet: 1, Protect: true}, lua.LString(name)); err != nil {
		return false
	}
	r := lua.LVAsBool(s.L.Get(-1))
	s.L.Pop(1)
	return r
}

func (s *lusScript) Tick() {
	s.frame++
	s.vals.Step()
	if err := s.L.CallByParam(lua.P{Fn: s.L.GetGlobal("barex_game_frame"), NRet: 0, Protect: true}, lua.LNumber(s.frame)); err != nil {
		s.errs++
	}
	s.a.Tick()
}

func (s *lusScript) Values() *UnitValues { return s.vals }

// ---------------------------------------------------------------- env

func (s *lusScript) makeEnv(fs *vfs.FS, names []string) *lua.LTable {
	L := s.L
	env := L.NewTable()
	env.RawSetString("unitID", lua.LNumber(1))
	env.RawSetString("unitDefID", lua.LNumber(1))
	env.RawSetString("script", L.NewTable())
	env.RawSetString("_G", env)
	attrs := L.NewTable()
	if mod := s.requireModule(fs, "common/unit_script_attributes"); mod != nil {
		if t, ok := mod.(*lua.LTable); ok {
			if get, ok := t.RawGetString("Get").(*lua.LFunction); ok {
				if err := L.CallByParam(lua.P{Fn: get, NRet: 1, Protect: true}, lua.LNumber(1)); err == nil {
					if r, ok := L.Get(-1).(*lua.LTable); ok {
						attrs = r
					}
					L.Pop(1)
				}
			}
		}
	}
	env.RawSetString("attributes", attrs)
	pieceMap := map[string]int{}
	for i, n := range names {
		if _, ok := pieceMap[n]; !ok {
			pieceMap[n] = i + 1
		}
	}
	env.RawSetString("piece", L.NewFunction(func(L *lua.LState) int {
		n := L.GetTop()
		for i := 1; i <= n; i++ {
			name := strings.ToLower(L.CheckString(i))
			idx, ok := pieceMap[name]
			if !ok {
				L.RaiseError("piece not found: %s", name)
				return 0
			}
			L.Push(lua.LNumber(idx))
		}
		return n
	}))
	cache := map[string]*lua.LFunction{}
	env.RawSetString("include", L.NewFunction(func(L *lua.LState) int {
		f := L.CheckString(1)
		fn, ok := cache[f]
		if !ok {
			p, found := fs.FindFirst("scripts/"+f, f)
			if !found {
				L.RaiseError("include: %s not found", f)
				return 0
			}
			data, _ := fs.Read(p)
			c, err := L.LoadString(lusHeader + string(data))
			if err != nil {
				L.RaiseError("include %s: %s", f, err.Error())
				return 0
			}
			fn = c
			cache[f] = fn
		}
		fn.Env = env
		top := L.GetTop()
		L.Push(fn)
		L.Call(0, lua.MultRet)
		return L.GetTop() - top
	}))
	mt := L.NewTable()
	mt.RawSetString("__index", L.Get(lua.GlobalsIndex))
	L.SetMetatable(env, mt)
	return env
}

func (s *lusScript) requireModule(fs *vfs.FS, name string) lua.LValue {
	L := s.L
	p := strings.ReplaceAll(name, ".", "/")
	if !strings.HasSuffix(p, ".lua") {
		p += ".lua"
	}
	data, err := fs.Read(p)
	if err != nil {
		return nil
	}
	fn, err := L.LoadString(string(data))
	if err != nil {
		return nil
	}
	if err := L.CallByParam(lua.P{Fn: fn, NRet: 1, Protect: true}); err != nil {
		return nil
	}
	r := L.Get(-1)
	L.Pop(1)
	return r
}

func (s *lusScript) install(fs *vfs.FS, u *game.UnitDef, names []string) {
	L := s.L
	a := s.a
	G := L.Get(lua.GlobalsIndex).(*lua.LTable)
	spring := L.GetGlobal("Spring").(*lua.LTable)
	us := L.NewTable()
	spring.RawSetString("UnitScript", us)
	reg := func(t *lua.LTable, name string, f lua.LGFunction) { t.RawSetString(name, L.NewFunction(f)) }

	pieceArg := func(L *lua.LState, i int) int { return L.CheckInt(i) - 1 }
	axisArg := func(L *lua.LState, i int) int {
		ax := L.CheckInt(i) - 1
		if ax < 0 || ax > 2 {
			L.RaiseError("bad axis")
		}
		return ax
	}
	turn := func(L *lua.LState) int {
		p, ax := pieceArg(L, 1), axisArg(L, 2)
		dest := float64(L.CheckNumber(3))
		speed := float64(L.OptNumber(4, 0))
		if speed == 0 {
			a.TurnNow(p, ax, dest)
		} else {
			a.Turn(p, ax, speed, dest)
		}
		return 0
	}
	move := func(L *lua.LState) int {
		p, ax := pieceArg(L, 1), axisArg(L, 2)
		dest := float64(L.CheckNumber(3))
		speed := float64(L.OptNumber(4, 0))
		if speed == 0 {
			a.MoveNow(p, ax, dest)
		} else {
			a.Move(p, ax, speed, dest)
		}
		return 0
	}
	spin := func(L *lua.LState) int {
		a.Spin(pieceArg(L, 1), axisArg(L, 2), float64(L.CheckNumber(3)), float64(L.OptNumber(4, 0)))
		return 0
	}
	stopSpin := func(L *lua.LState) int {
		a.StopSpin(pieceArg(L, 1), axisArg(L, 2), float64(L.OptNumber(3, 0)))
		return 0
	}
	scale := func(L *lua.LState) int {
		p := pieceArg(L, 1)
		dest := float64(L.CheckNumber(2))
		speed := float64(L.OptNumber(3, 0))
		if speed == 0 {
			a.ScaleNow(p, dest)
		} else {
			a.Scale(p, speed, dest)
		}
		return 0
	}
	setVis := func(L *lua.LState) int {
		a.SetVisible(pieceArg(L, 1), lua.LVAsBool(L.Get(2)))
		return 0
	}
	multi := func(f lua.LGFunction, n int) lua.LGFunction {
		return func(L *lua.LState) int {
			args := make([]lua.LValue, L.GetTop())
			for i := range args {
				args[i] = L.Get(i + 1)
			}
			for off := 0; off+n <= len(args); off += n {
				L.SetTop(0)
				for _, v := range args[off : off+n] {
					L.Push(v)
				}
				f(L)
			}
			L.SetTop(0)
			return 0
		}
	}
	reg(us, "Turn", turn)
	reg(us, "Move", move)
	reg(us, "Spin", spin)
	reg(us, "StopSpin", stopSpin)
	reg(us, "Scale", scale)
	reg(us, "SetPieceVisibility", setVis)
	reg(us, "MultiTurn", multi(turn, 4))
	reg(us, "MultiMove", multi(move, 4))
	reg(us, "MultiSpin", multi(spin, 4))
	reg(us, "MultiStopSpin", multi(stopSpin, 3))
	reg(us, "MultiScale", multi(scale, 3))
	reg(us, "MultiSetPieceVisibility", multi(setVis, 2))
	noop := func(L *lua.LState) int { return 0 }
	for _, n := range []string{"Explode", "EmitSfx", "AttachUnit", "DropUnit", "PlaySoundFile", "SetDeathScriptFinished",
		"ShowFlare", "MultiExplode", "SetUnitValue", "CreateScript", "UpdateCallIn"} {
		reg(us, n, noop)
	}
	reg(us, "SetUnitValue", func(L *lua.LState) int {
		if L.CheckInt(1) == 1 {
			s.vals.Activated = lua.LVAsBool(L.Get(2)) || (L.Get(2).Type() == lua.LTNumber && float64(L.ToNumber(2)) != 0)
		}
		return 0
	})
	reg(us, "GetUnitValue", func(L *lua.LState) int {
		switch L.CheckInt(1) {
		case 1:
			L.Push(lua.LBool(s.vals.Activated))
		case 4:
			L.Push(lua.LNumber(100))
		case 29:
			L.Push(lua.LNumber(s.vals.CurrentSpeed * cobScale))
		case 75:
			L.Push(lua.LNumber(s.vals.MaxSpeed * cobScale))
		default:
			L.Push(lua.LNumber(0))
		}
		return 1
	})
	waitFor := func(t AnimType) lua.LGFunction {
		return func(L *lua.LState) int {
			p := pieceArg(L, 1)
			ax := -1
			if t != AScale {
				ax = axisArg(L, 2)
			}
			L.Push(lua.LBool(a.NeedsWait(t, p, ax)))
			return 1
		}
	}
	reg(us, "WaitForTurn", waitFor(ATurn))
	reg(us, "WaitForMove", waitFor(AMove))
	reg(us, "WaitForScale", waitFor(AScale))
	isIn := func(t AnimType) lua.LGFunction {
		return func(L *lua.LState) int {
			p := pieceArg(L, 1)
			ax := -1
			if t != AScale {
				ax = axisArg(L, 2)
			}
			L.Push(lua.LBool(a.InAnim(t, p, ax)))
			return 1
		}
	}
	reg(us, "IsInTurn", isIn(ATurn))
	reg(us, "IsInMove", isIn(AMove))
	reg(us, "IsInSpin", isIn(ASpin))
	reg(us, "IsInScale", isIn(AScale))
	reg(us, "GetPieceTranslation", func(L *lua.LState) int {
		p := pieceArg(L, 1)
		if !a.valid(p) {
			return 0
		}
		ps := a.Pieces[p]
		for k := 0; k < 3; k++ {
			L.Push(lua.LNumber(ps.Pos[k] - ps.Offset[k]))
		}
		return 3
	})
	reg(us, "GetPieceRotation", func(L *lua.LState) int {
		p := pieceArg(L, 1)
		if !a.valid(p) {
			return 0
		}
		for k := 0; k < 3; k++ {
			L.Push(lua.LNumber(a.Pieces[p].Rot[k]))
		}
		return 3
	})
	reg(us, "GetPiecePosDir", func(L *lua.LState) int {
		p := pieceArg(L, 1)
		if !a.valid(p) {
			return 0
		}
		ps := a.Pieces[p]
		for k := 0; k < 3; k++ {
			L.Push(lua.LNumber(ps.Pos[k]))
		}
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(1))
		return 6
	})
	reg(us, "CallAsUnit", func(L *lua.LState) int {
		fn := L.CheckFunction(2)
		n := L.GetTop()
		L.Push(fn)
		for i := 3; i <= n; i++ {
			L.Push(L.Get(i))
		}
		L.Call(n-2, lua.MultRet)
		return L.GetTop() - n
	})
	reg(us, "GetActiveUnitID", func(L *lua.LState) int { L.Push(lua.LNumber(1)); return 1 })

	// Spring.* queries used by BAR unit scripts
	reg(spring, "GetGameFrame", func(L *lua.LState) int { L.Push(lua.LNumber(s.frame)); return 1 })
	reg(spring, "GetUnitDefID", func(L *lua.LState) int { L.Push(lua.LNumber(1)); return 1 })
	reg(spring, "GetUnitPieceMap", func(L *lua.LState) int {
		t := L.NewTable()
		for i, n := range names {
			if t.RawGetString(n) == lua.LNil {
				t.RawSetString(n, lua.LNumber(i+1))
			}
		}
		L.Push(t)
		return 1
	})
	reg(spring, "GetUnitPieceList", func(L *lua.LState) int {
		t := L.NewTable()
		for _, n := range names {
			t.Append(lua.LString(n))
		}
		L.Push(t)
		return 1
	})
	reg(spring, "GetUnitHealth", func(L *lua.LState) int {
		hp := u.Raw.Num("health", 100)
		L.Push(lua.LNumber(hp))
		L.Push(lua.LNumber(hp))
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(1))
		return 5
	})
	zeros := func(n int) lua.LGFunction {
		return func(L *lua.LState) int {
			for i := 0; i < n; i++ {
				L.Push(lua.LNumber(0))
			}
			return n
		}
	}
	reg(spring, "GetUnitPosition", zeros(3))
	reg(spring, "GetUnitBasePosition", zeros(3))
	reg(spring, "GetUnitPiecePosition", func(L *lua.LState) int {
		p := L.CheckInt(2) - 1
		if !a.valid(p) {
			return zeros(3)(L)
		}
		for k := 0; k < 3; k++ {
			L.Push(lua.LNumber(a.Pieces[p].Pos[k]))
		}
		return 3
	})
	reg(spring, "GetUnitVelocity", func(L *lua.LState) int {
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(s.vals.CurrentSpeed))
		L.Push(lua.LNumber(s.vals.CurrentSpeed))
		return 4
	})
	reg(spring, "GetUnitDirection", func(L *lua.LState) int {
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(0))
		L.Push(lua.LNumber(1))
		return 3
	})
	reg(spring, "GetUnitHeading", zeros(1))
	reg(spring, "GetUnitIsBeingBuilt", func(L *lua.LState) int { L.Push(lua.LFalse); L.Push(lua.LNumber(1)); return 2 })
	reg(spring, "GetUnitIsCloaked", func(L *lua.LState) int { L.Push(lua.LFalse); return 1 })
	reg(spring, "GetUnitIsStunned", func(L *lua.LState) int { L.Push(lua.LFalse); return 1 })
	reg(spring, "GetUnitIsDead", func(L *lua.LState) int { L.Push(lua.LFalse); return 1 })
	reg(spring, "ValidUnitID", func(L *lua.LState) int { L.Push(lua.LTrue); return 1 })
	reg(spring, "GetUnitTeam", zeros(1))
	reg(spring, "GetUnitAllyTeam", zeros(1))
	reg(spring, "GetUnitExperience", zeros(1))
	reg(spring, "GetUnitStates", func(L *lua.LState) int {
		t := L.NewTable()
		t.RawSetString("active", lua.LBool(s.vals.Activated))
		t.RawSetString("firestate", lua.LNumber(2))
		t.RawSetString("movestate", lua.LNumber(1))
		L.Push(t)
		return 1
	})
	reg(spring, "GetUnitWeaponState", func(L *lua.LState) int {
		key := L.OptString(3, "")
		switch strings.ToLower(key) {
		case "reloadtime":
			L.Push(lua.LNumber(maxReloadMs(u) / 1000))
		case "range":
			L.Push(lua.LNumber(500))
		default:
			L.Push(lua.LNumber(0))
		}
		return 1
	})
	reg(spring, "SetUnitWeaponState", func(L *lua.LState) int {
		w := L.CheckInt(2)
		if strings.EqualFold(L.OptString(3, ""), "aimReady") {
			if cb := s.aimDone[w]; cb != nil {
				delete(s.aimDone, w)
				cb(float64(L.OptNumber(4, 0)))
			}
		}
		return 0
	})
	reg(spring, "GetUnitRulesParam", func(L *lua.LState) int { L.Push(lua.LNil); return 1 })
	reg(spring, "GetGameRulesParam", func(L *lua.LState) int { L.Push(lua.LNil); return 1 })
	reg(spring, "GetUnitNearestEnemy", func(L *lua.LState) int { L.Push(lua.LNil); return 1 })
	reg(spring, "GetGroundHeight", zeros(1))
	reg(spring, "IsDevLuaEnabled", func(L *lua.LState) int { L.Push(lua.LFalse); return 1 })
	reg(spring, "GetUnitIsActive", func(L *lua.LState) int { L.Push(lua.LBool(s.vals.Activated)); return 1 })

	// math bit ops (Spring extension)
	mathT := L.GetGlobal("math").(*lua.LTable)
	bitop := func(f func(a, b int64) int64) lua.LGFunction {
		return func(L *lua.LState) int {
			r := int64(L.CheckNumber(1))
			for i := 2; i <= L.GetTop(); i++ {
				r = f(r, int64(L.CheckNumber(i)))
			}
			L.Push(lua.LNumber(r))
			return 1
		}
	}
	reg(mathT, "bit_and", bitop(func(a, b int64) int64 { return a & b }))
	reg(mathT, "bit_or", bitop(func(a, b int64) int64 { return a | b }))
	reg(mathT, "bit_xor", bitop(func(a, b int64) int64 { return a ^ b }))
	reg(mathT, "bit_inv", func(L *lua.LState) int { L.Push(lua.LNumber(^int64(L.CheckNumber(1)))); return 1 })
	reg(mathT, "round", func(L *lua.LState) int { L.Push(lua.LNumber(math.Round(float64(L.CheckNumber(1))))); return 1 })
	reg(mathT, "clamp", func(L *lua.LState) int {
		v, lo, hi := float64(L.CheckNumber(1)), float64(L.CheckNumber(2)), float64(L.CheckNumber(3))
		L.Push(lua.LNumber(math.Max(lo, math.Min(hi, v))))
		return 1
	})
	reg(G, "barex_log", func(L *lua.LState) int {
		s.errs++
		if s.errs < 4 {
			log.Printf("%s: %s", s.unitName, firstLine(L.CheckString(1)))
		}
		return 0
	})
	reg(G, "barex_aim_ready", func(L *lua.LState) int {
		w := L.CheckInt(1)
		if cb := s.aimDone[w]; cb != nil {
			delete(s.aimDone, w)
			cb(luaNum(L.Get(2)))
		}
		return 0
	})
	G.RawSetString("barex_longest_reload", lua.LNumber(maxReloadMs(u)))
	reg(G, "require", func(L *lua.LState) int {
		v := s.requireModule(fs, L.CheckString(1))
		if v == nil {
			v = L.NewTable()
		}
		L.Push(v)
		return 1
	})

	// constants
	cob := L.NewTable()
	for k, v := range map[string]int{
		"ACTIVATION": 1, "STANDINGMOVEORDERS": 2, "STANDINGFIREORDERS": 3, "HEALTH": 4, "INBUILDSTANCE": 5, "BUSY": 6,
		"PIECE_XZ": 7, "PIECE_Y": 8, "UNIT_XZ": 9, "UNIT_Y": 10, "UNIT_HEIGHT": 11, "XZ_ATAN": 12, "XZ_HYPOT": 13,
		"ATAN": 14, "HYPOT": 15, "GROUND_HEIGHT": 16, "BUILD_PERCENT_LEFT": 17, "YARD_OPEN": 18, "BUGGER_OFF": 19,
		"ARMORED": 20, "IN_WATER": 28, "CURRENT_SPEED": 29, "VETERAN_LEVEL": 32, "ON_ROAD": 34, "MAX_ID": 70,
		"MY_ID": 71, "UNIT_TEAM": 72, "UNIT_BUILD_PERCENT_LEFT": 73, "UNIT_ALLIED": 74, "MAX_SPEED": 75, "CLOAKED": 76,
		"WANT_CLOAK": 77, "GROUND_WATER_HEIGHT": 78, "UPRIGHT": 79, "POW": 80, "PRINT": 81, "HEADING": 82,
		"TARGET_ID": 83, "LAST_ATTACKER_ID": 84, "LOS_RADIUS": 85, "AIR_LOS_RADIUS": 86, "RADAR_RADIUS": 87,
		"JAMMER_RADIUS": 88, "SONAR_RADIUS": 89, "SONAR_JAM_RADIUS": 90, "SEISMIC_RADIUS": 91, "DO_SEISMIC_PING": 92,
		"CURRENT_FUEL": 93, "TRANSPORT_ID": 94, "SHIELD_POWER": 95, "STEALTH": 96, "CRASHING": 97, "CHANGE_TARGET": 98,
		"CEG_DAMAGE": 99, "COB_ID": 100, "PLAY_SOUND": 101, "KILL_UNIT": 102, "SET_WEAPON_UNIT_TARGET": 106,
		"SET_WEAPON_GROUND_TARGET": 107, "SONAR_STEALTH": 108, "REVERSING": 109,
	} {
		cob.RawSetString(k, lua.LNumber(v))
	}
	G.RawSetString("COB", cob)
	sfx := L.NewTable()
	for k, v := range map[string]int{
		"SHATTER": 1, "EXPLODE_ON_HIT": 2, "FALL": 4, "SMOKE": 8, "FIRE": 16, "NONE": 32, "NO_CEG_TRAIL": 64,
		"NO_HEATCLOUD": 128, "RECURSIVE": 256, "VTOL": 0, "WAKE": 2, "WAKE_2": 3, "REVERSE_WAKE": 4, "REVERSE_WAKE_2": 5,
		"WHITE_SMOKE": 257, "BLACK_SMOKE": 258, "BUBBLE": 259, "CEG": 1024, "FIRE_WEAPON": 2048, "DETONATE_WEAPON": 4096,
		"GLOBAL": 16384, "NO_SHATTER_SPEED": 512,
	} {
		sfx.RawSetString(k, lua.LNumber(v))
	}
	G.RawSetString("SFX", sfx)
	G.RawSetString("COBSCALE", lua.LNumber(65536))
	if L.GetGlobal("GG") == lua.LNil {
		G.RawSetString("GG", L.NewTable())
	}
	gameT := L.GetGlobal("Game").(*lua.LTable)
	gameT.RawSetString("gravity", lua.LNumber(120))
	logT := L.NewTable()
	for k, v := range map[string]int{"DEBUG": 0, "INFO": 1, "NOTICE": 2, "WARNING": 3, "ERROR": 4, "FATAL": 5} {
		logT.RawSetString(k, lua.LNumber(v))
	}
	G.RawSetString("LOG", logT)

	// UnitDefs / WeaponDefs
	ud := luaTable(L, u.Raw)
	camel := map[string]string{
		"customparams": "customParams", "objectname": "modelname", "buildpic": "buildpicname",
		"canfly": "canFly", "maxacc": "maxAcc", "maxdec": "maxDec", "turnrate": "turnRate",
		"workertime": "buildSpeed", "activatewhenbuilt": "activateWhenBuilt", "health": "health",
		"movementclass": "moveDef", "buildtime": "buildTime", "footprintx": "xsize", "footprintz": "zsize",
	}
	for k, v := range camel {
		if x := ud.RawGetString(k); x != lua.LNil {
			ud.RawSetString(v, x)
		}
	}
	ud.RawSetString("name", lua.LString(u.Name))
	ud.RawSetString("id", lua.LNumber(1))
	ud.RawSetString("scriptName", lua.LString(path.Base(u.Script)))
	ud.RawSetString("humanName", lua.LString(u.HumanName))
	ud.RawSetString("isBuilder", lua.LBool(u.IsBuilder))
	ud.RawSetString("isFactory", lua.LBool(u.IsFactory))
	ud.RawSetString("maxWeaponRange", lua.LNumber(500))
	ud.RawSetString("height", lua.LNumber(20))
	ud.RawSetString("radius", lua.LNumber(20))
	ud.RawSetString("speed", lua.LNumber(u.Speed))
	wdefs := L.NewTable()
	weapons := L.NewTable()
	wdT := u.Raw.Sub("weapondefs")
	for i, w := range u.Raw.Sub("weapons").Array() {
		wt, _ := w.(luax.Table)
		name := strings.ToLower(wt.Str("def"))
		def := luaTable(L, wdT.Sub(name))
		def.RawSetString("name", lua.LString(name))
		def.RawSetString("id", lua.LNumber(i+1))
		if cp := def.RawGetString("customparams"); cp != lua.LNil {
			def.RawSetString("customParams", cp)
		}
		wdefs.RawSetInt(i+1, def)
		e := L.NewTable()
		e.RawSetString("weaponDef", lua.LNumber(i+1))
		weapons.Append(e)
	}
	ud.RawSetString("weapons", weapons)
	if ud.RawGetString("customParams") == lua.LNil {
		ud.RawSetString("customParams", L.NewTable())
	}
	uds := L.NewTable()
	uds.RawSetInt(1, ud)
	G.RawSetString("UnitDefs", uds)
	udn := L.NewTable()
	udn.RawSetString(u.Name, ud)
	G.RawSetString("UnitDefNames", udn)
	G.RawSetString("WeaponDefs", wdefs)
	G.RawSetString("WeaponDefNames", L.NewTable())
	G.RawSetString("FeatureDefs", L.NewTable())
	G.RawSetString("FeatureDefNames", L.NewTable())
}

// luaTable converts a Go table back into Lua.
func luaTable(L *lua.LState, t luax.Table) *lua.LTable {
	out := L.NewTable()
	for k, v := range t {
		var key lua.LValue = lua.LString(k)
		if n, err := strconv.Atoi(k); err == nil {
			key = lua.LNumber(n)
		}
		switch x := v.(type) {
		case string:
			out.RawSet(key, lua.LString(x))
		case float64:
			out.RawSet(key, lua.LNumber(x))
		case bool:
			out.RawSet(key, lua.LBool(x))
		case luax.Table:
			out.RawSet(key, luaTable(L, x))
		}
	}
	return out
}
