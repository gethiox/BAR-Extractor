package anim

// COB bytecode loader and interpreter: a port of Recoil's CCobFile,
// CCobThread, CCobInstance and CCobEngine sufficient to run BAR unit
// scripts headlessly (no simulation side effects).

import (
	"bytes"
	"container/heap"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"strings"
)

const (
	opMove         = 0x10001000
	opTurn         = 0x10002000
	opSpin         = 0x10003000
	opStopSpin     = 0x10004000
	opShow         = 0x10005000
	opHide         = 0x10006000
	opCache        = 0x10007000
	opDontCache    = 0x10008000
	opMoveNow      = 0x1000B000
	opTurnNow      = 0x1000C000
	opShade        = 0x1000D000
	opDontShade    = 0x1000E000
	opEmitSfx      = 0x1000F000
	opScale        = 0x100A0000
	opScaleNow     = 0x100A1000
	opWaitTurn     = 0x10011000
	opWaitMove     = 0x10012000
	opWaitScale    = 0x100A2000
	opSleep        = 0x10013000
	opPushConst    = 0x10021001
	opPushLocal    = 0x10021002
	opPushStatic   = 0x10021004
	opCreateLocal  = 0x10022000
	opPopLocal     = 0x10023002
	opPopStatic    = 0x10023004
	opPopStack     = 0x10024000
	opAdd          = 0x10031000
	opSub          = 0x10032000
	opMul          = 0x10033000
	opDiv          = 0x10034000
	opMod          = 0x10034001
	opBitAnd       = 0x10035000
	opBitOr        = 0x10036000
	opBitXor       = 0x10037000
	opBitNot       = 0x10038000
	opRand         = 0x10041000
	opGetUnitVal   = 0x10042000
	opGet          = 0x10043000
	opSetLess      = 0x10051000
	opSetLessEq    = 0x10052000
	opSetGreater   = 0x10053000
	opSetGreaterEq = 0x10054000
	opSetEqual     = 0x10055000
	opSetNotEqual  = 0x10056000
	opLogAnd       = 0x10057000
	opLogOr        = 0x10058000
	opLogXor       = 0x10059000
	opLogNot       = 0x1005A000
	opStart        = 0x10061000
	opCall         = 0x10062000
	opRealCall     = 0x10062001
	opLuaCall      = 0x10062002
	opBatchLua     = 0x10062004
	opJump         = 0x10064000
	opReturn       = 0x10065000
	opJumpNotEq    = 0x10066000
	opSignal       = 0x10067000
	opSetSigMask   = 0x10068000
	opExplode      = 0x10071000
	opPlaySound    = 0x10072000
	opSet          = 0x10082000
	opAttach       = 0x10083000
	opDrop         = 0x10084000
	opSigLua       = 0x10090000

	lua0 = 110
	lua9 = 119
)

// CobFile is a parsed COB script.
type CobFile struct {
	Name          string
	ScriptNames   []string
	ScriptOffsets []int
	ScriptLengths []int
	PieceNames    []string
	Code          []int32
	NumStatics    int
	funcIdx       map[string]int
}

func ParseCob(name string, data []byte) (*CobFile, error) {
	if len(data) < 44 {
		return nil, errors.New("cob file too short")
	}
	le := binary.LittleEndian
	i32 := func(off int) int {
		if off < 0 || off+4 > len(data) {
			return 0
		}
		return int(int32(le.Uint32(data[off:])))
	}
	str := func(off int) string {
		if off <= 0 || off >= len(data) {
			return ""
		}
		e := bytes.IndexByte(data[off:], 0)
		if e < 0 {
			return string(data[off:])
		}
		return string(data[off : off+e])
	}
	numScripts := i32(4)
	numPieces := i32(8)
	totalLen := i32(12)
	numStatics := i32(16)
	offCodeIdx := i32(24)
	offNameIdx := i32(28)
	offPieceIdx := i32(32)
	offCode := i32(36)
	if numScripts < 0 || numScripts > 10000 || numPieces < 0 || numPieces > 10000 || offCode <= 0 || offCode > len(data) {
		return nil, errors.New("bad cob header")
	}
	f := &CobFile{Name: name, NumStatics: numStatics, funcIdx: map[string]int{}}
	for i := 0; i < numScripts; i++ {
		f.ScriptNames = append(f.ScriptNames, str(i32(offNameIdx+4*i)))
		f.ScriptOffsets = append(f.ScriptOffsets, i32(offCodeIdx+4*i))
	}
	for i := 0; i < numScripts; i++ {
		var l int
		if i < numScripts-1 {
			l = f.ScriptOffsets[i+1] - f.ScriptOffsets[i]
		} else {
			l = totalLen - f.ScriptOffsets[i]
		}
		f.ScriptLengths = append(f.ScriptLengths, l)
	}
	for i := 0; i < numPieces; i++ {
		f.PieceNames = append(f.PieceNames, strings.ToLower(str(i32(offPieceIdx+4*i))))
	}
	words := (len(data)-offCode)/4 + 4
	f.Code = make([]int32, words)
	for i := 0; i < words; i++ {
		o := offCode + 4*i
		if o+4 <= len(data) {
			f.Code[i] = int32(le.Uint32(data[o:]))
		}
	}
	for i, n := range f.ScriptNames {
		ln := strings.ToLower(n)
		if _, ok := f.funcIdx[ln]; !ok {
			f.funcIdx[ln] = i
		}
	}
	return f, nil
}

// FuncID returns the index of a script function (case-insensitive) or -1.
func (f *CobFile) FuncID(name string) int {
	if i, ok := f.funcIdx[strings.ToLower(name)]; ok {
		return i
	}
	return -1
}

// ---------------------------------------------------------------- engine

type threadState int

const (
	stRun threadState = iota
	stSleep
	stWaitTurn
	stWaitMove
	stWaitScale
	stDead
)

type callInfo struct {
	fn, ret, stackTop int
}

type cobThread struct {
	id         int
	inst       *CobInstance
	pc         int
	wakeTime   int
	paramCount int
	retCode    int
	signalMask int
	waitPiece  int
	waitAxis   int
	state      threadState
	callStack  []callInfo
	data       []int32
	luaArgs    [10]int32
	garbage    bool
	onDone     func(ret int)
}

type sleeper struct{ id, wt int }
type sleepHeap []sleeper

func (h sleepHeap) Len() int { return len(h) }
func (h sleepHeap) Less(i, j int) bool {
	return h[i].wt < h[j].wt || (h[i].wt == h[j].wt && h[i].id < h[j].id)
}
func (h sleepHeap) Swap(i, j int) { h[i], h[j] = h[j], h[i] }
func (h *sleepHeap) Push(x any)   { *h = append(*h, x.(sleeper)) }
func (h *sleepHeap) Pop() any {
	old := *h
	x := old[len(old)-1]
	*h = old[:len(old)-1]
	return x
}

// CobEngine schedules threads like CCobEngine (one engine per baked unit).
type CobEngine struct {
	threads      map[int]*cobThread
	addedThreads []*cobThread
	removed      []int
	running      []int
	waiting      []int
	sleeping     sleepHeap
	currentTime  int
	counter      int
	errors       int
}

func newCobEngine() *CobEngine {
	return &CobEngine{threads: map[int]*cobThread{}}
}

func (e *CobEngine) genID() int { id := e.counter; e.counter++; return id }

func (e *CobEngine) addThread(t *cobThread) {
	if t.id < 0 {
		t.id = e.genID()
	}
	e.threads[t.id] = t
	t.inst.threadIDs = append(t.inst.threadIDs, t.id)
}

func (e *CobEngine) removeThread(id int) {
	if t, ok := e.threads[id]; ok {
		t.stop()
		delete(e.threads, id)
	}
}

func (e *CobEngine) processQueued() {
	for _, id := range e.removed {
		e.removeThread(id)
	}
	e.removed = e.removed[:0]
	for _, t := range e.addedThreads {
		e.addThread(t)
	}
	e.addedThreads = e.addedThreads[:0]
}

func (e *CobEngine) schedule(t *cobThread) {
	switch t.state {
	case stRun:
		e.waiting = append(e.waiting, t.id)
	case stSleep:
		heap.Push(&e.sleeping, sleeper{t.id, t.wakeTime})
	}
}

func (e *CobEngine) tickThread(t *cobThread) {
	if t != nil && !t.tick() {
		e.removeThread(t.id)
	}
}

// Tick advances by one simulation frame.
func (e *CobEngine) Tick() {
	e.currentTime += frameMs
	for _, id := range e.running {
		if t, ok := e.threads[id]; ok {
			e.tickThread(t)
		}
	}
	e.running = e.running[:0]
	e.running, e.waiting = e.waiting, e.running
	e.processQueued()
	for e.sleeping.Len() > 0 {
		top := e.sleeping[0]
		t, ok := e.threads[top.id]
		if !ok {
			heap.Pop(&e.sleeping)
			continue
		}
		if t.wakeTime >= e.currentTime {
			break
		}
		heap.Pop(&e.sleeping)
		switch t.state {
		case stSleep:
			t.state = stRun
			e.tickThread(t)
		case stDead:
			e.removeThread(t.id)
		}
	}
	e.processQueued()
}

// ---------------------------------------------------------------- instance

// UnitValues supplies GET values the scripts query.
type UnitValues struct {
	MaxSpeed     float64 // elmos per frame
	CurrentSpeed float64 // elmos per frame
	TargetSpeed  float64 // CurrentSpeed approaches this by Accel/Decel
	Accel        float64 // elmos per frame^2
	Decel        float64
	Activated    bool
	InWater      bool
	Radius       float64
	Heading      int
}

// CobInstance runs one unit's COB script against an Animator.
type CobInstance struct {
	File      *CobFile
	Eng       *CobEngine
	Anim      *Animator
	statics   []int32
	pieceMap  []int // script piece -> model piece (-1)
	threadIDs []int
	Values    *UnitValues
	shared    map[int]int32
	rng       uint32
	busy      bool
	// FlareShown is set when a flare piece is shown in a Fire script.
	inBuildStance bool
	yardOpen      bool
	armored       bool
}

func NewCobInstance(f *CobFile, a *Animator, pieceNames []string, vals *UnitValues) *CobInstance {
	ci := &CobInstance{File: f, Eng: newCobEngine(), Anim: a, Values: vals, shared: map[int]int32{}, rng: 0x9e3779b9}
	ci.statics = make([]int32, max(f.NumStatics, 0))
	for _, sp := range f.PieceNames {
		idx := -1
		for i, n := range pieceNames {
			if n == sp {
				idx = i
				break
			}
		}
		if idx < 0 {
			for i, n := range pieceNames {
				if strings.EqualFold(n, sp) {
					idx = i
					break
				}
			}
		}
		ci.pieceMap = append(ci.pieceMap, idx)
	}
	a.OnAnimFinished = ci.animFinished
	return ci
}

func (ci *CobInstance) piece(sp int32) int {
	if sp < 0 || int(sp) >= len(ci.pieceMap) {
		return -1
	}
	return ci.pieceMap[sp]
}

func (ci *CobInstance) animFinished(t AnimType, piece, axis int) {
	// translate model piece back to script piece index
	for _, id := range ci.threadIDs {
		th, ok := ci.Eng.threads[id]
		if !ok {
			continue
		}
		wp := ci.piece(int32(th.waitPiece))
		if wp != piece || th.waitAxis != axis {
			continue
		}
		if !((th.state == stWaitMove && t == AMove) || (th.state == stWaitTurn && t == ATurn) || (th.state == stWaitScale && t == AScale)) {
			continue
		}
		th.state = stRun
		th.waitPiece, th.waitAxis = -1, -1
		ci.Eng.schedule(th)
	}
}

func (ci *CobInstance) random(lo, hi int32) int32 {
	// xorshift; deterministic
	ci.rng ^= ci.rng << 13
	ci.rng ^= ci.rng >> 17
	ci.rng ^= ci.rng << 5
	n := int64(hi) - int64(lo) + 1
	if n <= 0 {
		return lo
	}
	return lo + int32(int64(ci.rng)%n)
}

// HasFunc reports whether the script defines a (non-empty) function.
func (ci *CobInstance) HasFunc(name string) bool {
	id := ci.File.FuncID(name)
	return id >= 0 && ci.File.ScriptLengths[id] > 0
}

// Call runs a callin like CCobInstance::RealCall. onDone (optional) is
// invoked with the return code once the thread finishes.
func (ci *CobInstance) Call(name string, args []int32, onDone func(ret int)) []int32 {
	fn := ci.File.FuncID(name)
	if fn < 0 {
		if onDone != nil {
			onDone(-1)
		}
		return nil
	}
	t := &cobThread{id: ci.Eng.genID(), inst: ci, waitPiece: -1, waitAxis: -1, retCode: -1}
	t.onDone = onDone
	t.start(fn, 0, args)
	var out []int32
	if !t.tick() {
		out = append(out, t.data...)
		t.stop()
	} else {
		ci.Eng.addThread(t)
	}
	ci.Eng.processQueued()
	return out
}

func (ci *CobInstance) signal(sig int32) {
	for _, id := range ci.threadIDs {
		t, ok := ci.Eng.threads[id]
		if !ok {
			continue
		}
		if int32(t.signalMask)&sig == 0 {
			continue
		}
		t.state = stDead
		ci.Eng.removed = append(ci.Eng.removed, t.id)
	}
}

func (ci *CobInstance) removeThreadID(id int) {
	for i, x := range ci.threadIDs {
		if x == id {
			ci.threadIDs = append(ci.threadIDs[:i], ci.threadIDs[i+1:]...)
			return
		}
	}
}

func packXZ(x, z float64) int32 { return int32(int32(x)<<16 + (int32(z) & 0xffff)) }
func unpackX(v int32) float64   { return float64(int16(uint32(v) >> 16)) }
func unpackZ(v int32) float64   { return float64(int16(uint32(v) & 0xffff)) }

func (ci *CobInstance) getUnitVal(val, p1, p2, p3, p4 int32) int32 {
	v := ci.Values
	switch val {
	case 1: // ACTIVATION
		return b2i(v.Activated)
	case 4: // HEALTH
		return 100
	case 5:
		return b2i(ci.inBuildStance)
	case 6:
		return b2i(ci.busy)
	case 7: // PIECE_XZ
		p := ci.piece(p1)
		if p < 0 {
			return 0
		}
		pos := ci.Anim.Pieces[p].Pos
		return packXZ(pos[0], pos[2])
	case 8: // PIECE_Y
		p := ci.piece(p1)
		if p < 0 {
			return 0
		}
		return int32(ci.Anim.Pieces[p].Pos[1] * cobScale)
	case 9: // UNIT_XZ
		return packXZ(0, 0)
	case 10, 16, 78: // UNIT_Y, GROUND_HEIGHT, GROUND_WATER_HEIGHT
		return 0
	case 11: // UNIT_HEIGHT
		return int32(v.Radius * cobScale)
	case 12: // XZ_ATAN
		return int32(rad2TaAng*atan2(unpackX(p1), unpackZ(p1)) + 32768 - float64(v.Heading))
	case 13: // XZ_HYPOT
		return int32(hypot(unpackX(p1), unpackZ(p1)) * cobScale)
	case 14: // ATAN
		return int32(rad2TaAng * atan2(float64(p1), float64(p2)))
	case 15: // HYPOT
		return int32(hypot(float64(p1), float64(p2)))
	case 17, 73: // BUILD_PERCENT_LEFT
		return 0
	case 18:
		return b2i(ci.yardOpen)
	case 20:
		return b2i(ci.armored)
	case 28: // IN_WATER
		return b2i(v.InWater)
	case 29: // CURRENT_SPEED
		return int32(v.CurrentSpeed * cobScale)
	case 32, 34:
		return 0
	case 70:
		return 32000
	case 71:
		return 1
	case 72:
		return 0
	case 74:
		return 1
	case 75: // MAX_SPEED
		return int32(v.MaxSpeed * cobScale)
	case 79: // UPRIGHT
		return 1
	case 80: // POW
		return int32(pow(float64(p1)/cobScale, float64(p2)/cobScale) * cobScale)
	case 82: // HEADING
		return int32(v.Heading)
	case 83:
		return -1
	case 84, 94:
		return -1
	case 95: // SHIELD_POWER
		return int32(cobScale * 1000)
	case 100:
		return 0
	case 109: // REVERSING
		return 0
	case 125, 126, 127, 128, 129, 130:
		return 0
	case 131:
		return min(p1, p2)
	case 132:
		return max(p1, p2)
	case 133:
		if p1 < 0 {
			return -p1
		}
		return p1
	case 134: // GAME_FRAME
		return int32(ci.Eng.currentTime / frameMs)
	case 135:
		return int32(1024 * sin(taAng2Rad*float64(p1)))
	case 136:
		return int32(1024 * cos(taAng2Rad*float64(p1)))
	case 137:
		return int32(1024 * tan(taAng2Rad*float64(p1)))
	case 138:
		if p1 < 0 {
			return 0
		}
		return int32(sqrt(float64(p1)))
	case 139, 140: // PIECE_HEADING / PITCH
		return 0
	}
	if val >= 1024 && val < 5120 {
		return ci.shared[int(val)]
	}
	return 0
}

func (ci *CobInstance) setUnitVal(val, param int32) {
	switch val {
	case 1:
		ci.Values.Activated = param != 0
	case 5:
		ci.inBuildStance = param != 0
	case 6:
		ci.busy = param != 0
	case 18:
		ci.yardOpen = param != 0
	case 20:
		ci.armored = param != 0
	}
	if val >= 1024 && val < 5120 {
		ci.shared[int(val)] = param
	}
}

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// ---------------------------------------------------------------- thread

func (t *cobThread) start(fn, sigMask int, args []int32) {
	t.state = stRun
	t.pc = t.inst.File.ScriptOffsets[fn]
	t.paramCount = len(args)
	t.signalMask = sigMask
	t.callStack = append(t.callStack, callInfo{fn: fn, ret: -1, stackTop: 0})
	if len(args) > 0 {
		t.data = append(t.data[:0], args...)
	}
}

func (t *cobThread) stop() {
	if t.garbage {
		return
	}
	t.garbage = true
	if t.onDone != nil {
		cb := t.onDone
		t.onDone = nil
		cb(t.retCode)
	}
	t.inst.removeThreadID(t.id)
	t.state = stDead
}

func (t *cobThread) pop() int32 {
	if len(t.data) == 0 {
		return 0
	}
	v := t.data[len(t.data)-1]
	t.data = t.data[:len(t.data)-1]
	return v
}

func (t *cobThread) push(v int32) { t.data = append(t.data, v) }

func (t *cobThread) next() int32 {
	code := t.inst.File.Code
	if t.pc < 0 || t.pc >= len(code) {
		panic(errCodeRange)
	}
	v := code[t.pc]
	t.pc++
	return v
}

var errCodeRange = errors.New("pc out of range")

func (t *cobThread) frame() int { return t.callStack[len(t.callStack)-1].stackTop }

// tick runs until the thread blocks or dies. Returns false if dead.
func (t *cobThread) tick() (alive bool) {
	if t.state == stDead {
		return false
	}
	defer func() {
		if r := recover(); r != nil {
			t.inst.Eng.errors++
			t.state = stDead
			alive = false
		}
	}()
	ci := t.inst
	f := ci.File
	a := ci.Anim
	t.state = stRun
	steps := 0
	for t.state == stRun {
		steps++
		if steps > 2_000_000 {
			// runaway loop without sleep; kill thread
			t.state = stDead
			return false
		}
		op := t.next()
		switch op {
		case opPushConst:
			t.push(t.next())
		case opSleep:
			r := t.pop()
			t.wakeTime = ci.Eng.currentTime + int(r)
			t.state = stSleep
			ci.Eng.schedule(t)
			return true
		case opSpin:
			p, ax := t.next(), t.next()
			speed := t.pop()
			accel := t.pop()
			if ax == 2 {
				speed = -speed
			}
			if mp := ci.piece(p); mp >= 0 && ax >= 0 && ax < 3 {
				a.Spin(mp, int(ax), float64(speed)*taAng2Rad, float64(accel)*taAng2Rad)
			}
		case opStopSpin:
			p, ax := t.next(), t.next()
			decel := t.pop()
			if mp := ci.piece(p); mp >= 0 && ax >= 0 && ax < 3 {
				a.StopSpin(mp, int(ax), float64(decel)*taAng2Rad)
			}
		case opReturn:
			t.retCode = int(t.pop())
			cs := t.callStack[len(t.callStack)-1]
			if cs.ret == -1 {
				t.state = stDead
				return false
			}
			t.pc = cs.ret
			if len(t.data) > cs.stackTop {
				t.data = t.data[:cs.stackTop]
			}
			t.callStack = t.callStack[:len(t.callStack)-1]
		case opShade, opDontShade, opCache, opDontCache:
			t.next()
		case opSigLua:
			t.state = stDead
			return false
		case opBatchLua:
			t.next()
			n := int(t.next())
			t.dropArgs(n)
			t.retCode = 1
		case opCall:
			r1 := t.next()
			t.pc--
			if int(r1) < len(f.ScriptNames) && strings.HasPrefix(f.ScriptNames[r1], "lua_") {
				f.Code[t.pc-1] = opLuaCall
				t.luaCall()
				break
			}
			f.Code[t.pc-1] = opRealCall
			fallthrough
		case opRealCall:
			fn, nargs := t.next(), t.next()
			if int(fn) >= len(f.ScriptLengths) || fn < 0 {
				t.state = stDead
				return false
			}
			if f.ScriptLengths[fn] == 0 {
				break
			}
			t.callStack = append(t.callStack, callInfo{fn: int(fn), ret: t.pc, stackTop: len(t.data) - int(nargs)})
			t.paramCount = int(nargs)
			t.pc = f.ScriptOffsets[fn]
		case opLuaCall:
			t.luaCall()
		case opPopStatic:
			idx, v := t.next(), t.pop()
			if int(idx) < len(ci.statics) && idx >= 0 {
				ci.statics[idx] = v
			}
		case opPopStack:
			t.pop()
		case opStart:
			fn, nargs := t.next(), t.next()
			if fn < 0 || int(fn) >= len(f.ScriptLengths) || f.ScriptLengths[fn] == 0 {
				break
			}
			nt := &cobThread{id: ci.Eng.genID(), inst: ci, waitPiece: -1, waitAxis: -1, retCode: -1}
			for i := 0; i < int(nargs); i++ {
				nt.data = append(nt.data, t.pop())
			}
			nt.start(int(fn), t.signalMask, nil)
			ci.Eng.schedule(nt)
			ci.Eng.addedThreads = append(ci.Eng.addedThreads, nt)
		case opCreateLocal:
			if t.paramCount == 0 {
				t.push(0)
			} else {
				t.paramCount--
			}
		case opGetUnitVal:
			v := t.pop()
			if v >= lua0 && v <= lua9 {
				t.push(t.luaArgs[v-lua0])
				break
			}
			t.push(ci.getUnitVal(v, 0, 0, 0, 0))
		case opJumpNotEq:
			addr, v := t.next(), t.pop()
			if v == 0 {
				t.pc = int(addr)
			}
		case opJump:
			t.pc = int(t.next())
		case opPopLocal:
			idx, v := t.next(), t.pop()
			i := t.frame() + int(idx)
			if i >= 0 && i < len(t.data) {
				t.data[i] = v
			}
		case opPushLocal:
			idx := t.next()
			i := t.frame() + int(idx)
			if i >= 0 && i < len(t.data) {
				t.push(t.data[i])
			} else {
				t.push(0)
			}
		case opBitAnd:
			x, y := t.pop(), t.pop()
			t.push(x & y)
		case opBitOr:
			x, y := t.pop(), t.pop()
			t.push(x | y)
		case opBitXor:
			x, y := t.pop(), t.pop()
			t.push(x ^ y)
		case opBitNot:
			t.push(^t.pop())
		case opExplode:
			t.next()
			t.pop()
		case opPlaySound:
			t.next()
			t.pop()
		case opPushStatic:
			idx := t.next()
			if idx >= 0 && int(idx) < len(ci.statics) {
				t.push(ci.statics[idx])
			}
		case opSetNotEqual:
			x, y := t.pop(), t.pop()
			t.push(b2i(x != y))
		case opSetEqual:
			x, y := t.pop(), t.pop()
			t.push(b2i(x == y))
		case opSetLess:
			y, x := t.pop(), t.pop()
			t.push(b2i(x < y))
		case opSetLessEq:
			y, x := t.pop(), t.pop()
			t.push(b2i(x <= y))
		case opSetGreater:
			y, x := t.pop(), t.pop()
			t.push(b2i(x > y))
		case opSetGreaterEq:
			y, x := t.pop(), t.pop()
			t.push(b2i(x >= y))
		case opRand:
			hi, lo := t.pop(), t.pop()
			t.push(ci.random(lo, hi))
		case opEmitSfx:
			t.pop()
			t.next()
		case opMul:
			x, y := t.pop(), t.pop()
			t.push(x * y)
		case opSignal:
			ci.signal(t.pop())
		case opSetSigMask:
			t.signalMask = int(t.pop())
		case opTurn:
			// engine pops the destination first, then the speed
			dest, speed := t.pop(), t.pop()
			p, ax := t.next(), t.next()
			d := dest
			if ax == 2 {
				d = -d
			}
			if mp := ci.piece(p); mp >= 0 && ax >= 0 && ax < 3 {
				a.Turn(mp, int(ax), float64(speed)*taAng2Rad, float64(d)*taAng2Rad)
			}
		case opGet:
			p4, p3, p2, p1, v := t.pop(), t.pop(), t.pop(), t.pop(), t.pop()
			if v >= lua0 && v <= lua9 {
				t.push(t.luaArgs[v-lua0])
				break
			}
			t.push(ci.getUnitVal(v, p1, p2, p3, p4))
		case opAdd:
			y, x := t.pop(), t.pop()
			t.push(x + y)
		case opSub:
			y, x := t.pop(), t.pop()
			t.push(x - y)
		case opDiv:
			y, x := t.pop(), t.pop()
			if y != 0 {
				t.push(x / y)
			} else {
				t.push(1000)
			}
		case opMod:
			y, x := t.pop(), t.pop()
			if y != 0 {
				t.push(x % y)
			} else {
				t.push(0)
			}
		case opMove:
			p, ax := t.next(), t.next()
			dest, speed := t.pop(), t.pop()
			if ax == 0 {
				dest = -dest
			}
			if mp := ci.piece(p); mp >= 0 && ax >= 0 && ax < 3 {
				a.Move(mp, int(ax), float64(speed)/cobScale, float64(dest)/cobScale)
			}
		case opMoveNow:
			p, ax := t.next(), t.next()
			dest := t.pop()
			if ax == 0 {
				dest = -dest
			}
			if mp := ci.piece(p); mp >= 0 && ax >= 0 && ax < 3 {
				a.MoveNow(mp, int(ax), float64(dest)/cobScale)
			}
		case opTurnNow:
			p, ax := t.next(), t.next()
			dest := t.pop()
			if ax == 2 {
				dest = -dest
			}
			if mp := ci.piece(p); mp >= 0 && ax >= 0 && ax < 3 {
				a.TurnNow(mp, int(ax), float64(dest)*taAng2Rad)
			}
		case opScale:
			p := t.next()
			// engine: r3 = pop (dest), r2 = pop (speed)
			dest, speed := t.pop(), t.pop()
			if mp := ci.piece(p); mp >= 0 {
				a.Scale(mp, float64(speed)/cobScale, float64(dest)/cobScale)
			}
		case opScaleNow:
			p := t.next()
			dest := t.pop()
			if mp := ci.piece(p); mp >= 0 {
				a.ScaleNow(mp, float64(dest)/cobScale)
			}
		case opWaitTurn, opWaitMove:
			p, ax := t.next(), t.next()
			typ := ATurn
			st := stWaitTurn
			if op == opWaitMove {
				typ, st = AMove, stWaitMove
			}
			if mp := ci.piece(p); mp >= 0 && a.NeedsWait(typ, mp, int(ax)) {
				t.state = st
				t.waitPiece, t.waitAxis = int(p), int(ax)
				return true
			}
		case opWaitScale:
			p := t.next()
			if mp := ci.piece(p); mp >= 0 && a.NeedsWait(AScale, mp, -1) {
				t.state = stWaitScale
				t.waitPiece, t.waitAxis = int(p), -1
				return true
			}
		case opSet:
			v2, v1 := t.pop(), t.pop()
			if v1 >= lua0 && v1 <= lua9 {
				t.luaArgs[v1-lua0] = v2
				break
			}
			ci.setUnitVal(v1, v2)
		case opAttach:
			t.pop()
			t.pop()
			t.pop()
		case opDrop:
			t.pop()
		case opLogNot:
			t.push(b2i(t.pop() == 0))
		case opLogAnd:
			x, y := t.pop(), t.pop()
			t.push(b2i(x != 0 && y != 0))
		case opLogOr:
			x, y := t.pop(), t.pop()
			t.push(b2i(x != 0 || y != 0))
		case opLogXor:
			x, y := t.pop(), t.pop()
			t.push(b2i((x != 0) != (y != 0)))
		case opHide:
			if mp := ci.piece(t.next()); mp >= 0 {
				a.SetVisible(mp, false)
			}
		case opShow:
			p := t.next()
			// show inside Fire scripts only flashes a flare; keep hidden
			fnName := strings.ToLower(f.ScriptNames[t.callStack[len(t.callStack)-1].fn])
			if strings.HasPrefix(fnName, "fireweapon") || strings.HasPrefix(fnName, "fireprimary") ||
				strings.HasPrefix(fnName, "firesecondary") || strings.HasPrefix(fnName, "firetertiary") {
				break
			}
			if mp := ci.piece(p); mp >= 0 {
				a.SetVisible(mp, true)
			}
		default:
			t.state = stDead
			ci.Eng.errors++
			return false
		}
	}
	return t.state != stDead
}

func (t *cobThread) dropArgs(n int) {
	if n > len(t.data) {
		n = len(t.data)
	}
	if n > 0 {
		t.data = t.data[:len(t.data)-n]
	}
}

func (t *cobThread) luaCall() {
	t.next()
	n := int(t.next())
	t.dropArgs(n)
	t.luaArgs[0] = 0
	t.retCode = 0
}

func (ci *CobInstance) String() string {
	return fmt.Sprintf("cob(%s)", ci.File.Name)
}

// Step advances the simulated unit speed by one frame.
func (v *UnitValues) Step() {
	if v.CurrentSpeed < v.TargetSpeed {
		a := v.Accel
		if a <= 0 {
			a = v.TargetSpeed
		}
		v.CurrentSpeed = math.Min(v.TargetSpeed, v.CurrentSpeed+a)
	} else if v.CurrentSpeed > v.TargetSpeed {
		d := v.Decel
		if d <= 0 {
			d = v.CurrentSpeed
		}
		v.CurrentSpeed = math.Max(v.TargetSpeed, v.CurrentSpeed-d)
	}
}
