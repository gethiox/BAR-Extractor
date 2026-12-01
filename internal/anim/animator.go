package anim

import (
	"math"
	"sort"
)

// Faithful port of the Recoil CUnitScript piece animation system
// (Turn/Move/Spin/Scale with per-frame stepping).

const (
	GameSpeed = 30
	frameMs   = 1000 / GameSpeed // 33, as used by the engine
	tickRate  = 1000 / frameMs   // 30
	twoPi     = 2 * math.Pi
	cobScale  = 65536.0
	taAng2Rad = math.Pi / 32768.0
	rad2TaAng = 32768.0 / math.Pi
)

type AnimType int

const (
	ATurn AnimType = iota
	ASpin
	AMove
	AScale
)

type PieceState struct {
	Offset  [3]float64 // original model offset
	Pos     [3]float64 // offset + script movement
	Rot     [3]float64 // radians, engine axes
	Scale   float64
	Visible bool
	Valid   bool
}

type animInfo struct {
	typ        AnimType
	piece      int
	axis       int
	speed      float64
	dest       float64
	accel      float64
	done       bool
	hasWaiting bool
}

// Animator holds piece transforms and running animations of one unit.
// Piece indices are model piece indices.
type Animator struct {
	Pieces []PieceState
	anims  []*animInfo
	// OnAnimFinished is called for finished animations that had waiters.
	OnAnimFinished func(t AnimType, piece, axis int)
}

func NewAnimator(offsets [][3]float64) *Animator {
	a := &Animator{Pieces: make([]PieceState, len(offsets))}
	for i, o := range offsets {
		a.Pieces[i] = PieceState{Offset: o, Pos: o, Scale: 1, Visible: true, Valid: true}
	}
	return a
}

func clampRad(f float64) float64 {
	f = math.Mod(f, twoPi)
	if f < 0 {
		f += twoPi
	}
	if f >= twoPi {
		f = 0
	}
	return f
}

func sign(f float64) float64 {
	if f < 0 {
		return -1
	}
	return 1
}

func moveToward(cur *float64, dest, speed float64) bool {
	delta := dest - *cur
	if math.Abs(delta) <= speed {
		*cur = dest
		return true
	}
	*cur += speed * sign(delta)
	return false
}

func turnToward(cur *float64, dest, speed float64) bool {
	delta := math.Mod(dest-*cur+3*math.Pi, twoPi) - math.Pi
	if math.Abs(delta) <= speed {
		*cur = dest
		return true
	}
	*cur = clampRad(*cur + speed*sign(delta))
	return false
}

func doSpin(cur *float64, dest float64, speed *float64, accel float64, divisor int) bool {
	delta := dest - *speed
	if math.Abs(delta) <= accel {
		*speed = dest
		if *speed == 0 {
			return true
		}
	} else {
		*speed += accel * (float64(GameSpeed) / float64(divisor)) * sign(delta)
	}
	*cur = clampRad(*cur + *speed/float64(divisor))
	return false
}

func (a *Animator) valid(p int) bool { return p >= 0 && p < len(a.Pieces) && a.Pieces[p].Valid }

func (a *Animator) find(t AnimType, piece, axis int) int {
	for i, ai := range a.anims {
		if ai.typ == t && ai.piece == piece && ai.axis == axis {
			return i
		}
	}
	return -1
}

func (a *Animator) removeAnim(t AnimType, idx int) {
	if idx < 0 {
		return
	}
	ai := a.anims[idx]
	if ai.hasWaiting && a.OnAnimFinished != nil {
		a.OnAnimFinished(t, ai.piece, ai.axis)
	}
	last := len(a.anims) - 1
	a.anims[idx] = a.anims[last]
	a.anims = a.anims[:last]
}

func (a *Animator) addAnim(t AnimType, piece, axis int, speed, dest, accel float64) {
	if !a.valid(piece) {
		return
	}
	destf := dest
	if t == AMove {
		destf = a.Pieces[piece].Offset[axis] + dest
	} else if t == ATurn {
		destf = clampRad(dest)
	}
	switch t {
	case ATurn:
		a.removeAnim(ASpin, a.find(ASpin, piece, axis))
	case ASpin:
		a.removeAnim(ATurn, a.find(ATurn, piece, axis))
	}
	idx := a.find(t, piece, axis)
	var ai *animInfo
	if idx < 0 {
		ai = &animInfo{typ: t, axis: axis, piece: piece}
		a.anims = append(a.anims, ai)
	} else {
		ai = a.anims[idx]
	}
	ai.dest = destf
	ai.speed = speed
	ai.accel = accel
	ai.done = false
}

func (a *Animator) Spin(piece, axis int, speed, accel float64) {
	if idx := a.find(ASpin, piece, axis); idx >= 0 {
		ai := a.anims[idx]
		ai.dest = speed
		if accel > 0 {
			ai.accel = accel
		} else {
			ai.speed = speed
			ai.accel = 0
		}
		return
	}
	if accel <= 0 {
		a.addAnim(ASpin, piece, axis, speed, speed, 0)
	} else {
		a.addAnim(ASpin, piece, axis, 0, speed, accel)
	}
}

func (a *Animator) StopSpin(piece, axis int, decel float64) {
	idx := a.find(ASpin, piece, axis)
	if decel <= 0 {
		a.removeAnim(ASpin, idx)
		return
	}
	if idx < 0 {
		return
	}
	a.anims[idx].dest = 0
	a.anims[idx].accel = decel
}

func (a *Animator) Turn(piece, axis int, speed, dest float64) {
	a.addAnim(ATurn, piece, axis, math.Abs(speed), clampRad(dest), 0)
}

func (a *Animator) Move(piece, axis int, speed, dest float64) {
	a.addAnim(AMove, piece, axis, math.Abs(speed), dest, 0)
}

func (a *Animator) Scale(piece int, speed, dest float64) {
	a.addAnim(AScale, piece, -1, math.Abs(speed), dest, 0)
}

func (a *Animator) MoveNow(piece, axis int, dest float64) {
	if !a.valid(piece) {
		return
	}
	a.Pieces[piece].Pos[axis] = a.Pieces[piece].Offset[axis] + dest
}

func (a *Animator) TurnNow(piece, axis int, dest float64) {
	if !a.valid(piece) {
		return
	}
	a.Pieces[piece].Rot[axis] = clampRad(dest)
}

func (a *Animator) ScaleNow(piece int, dest float64) {
	if !a.valid(piece) {
		return
	}
	a.Pieces[piece].Scale = dest
}

func (a *Animator) SetVisible(piece int, v bool) {
	if !a.valid(piece) {
		return
	}
	a.Pieces[piece].Visible = v
}

// NeedsWait marks an animation as waited upon.
func (a *Animator) NeedsWait(t AnimType, piece, axis int) bool {
	idx := a.find(t, piece, axis)
	if idx < 0 {
		return false
	}
	ai := a.anims[idx]
	if ai.done {
		return false
	}
	ai.hasWaiting = true
	return true
}

// InAnim reports whether a turn/move is in progress (Lua IsInTurn etc).
func (a *Animator) InAnim(t AnimType, piece, axis int) bool {
	idx := a.find(t, piece, axis)
	return idx >= 0 && !a.anims[idx].done
}

// Tick advances all animations by one frame (TickAllAnims +
// TickAnimFinished).
func (a *Animator) Tick() {
	sort.SliceStable(a.anims, func(i, j int) bool {
		x, y := a.anims[i], a.anims[j]
		if x.piece != y.piece {
			return x.piece < y.piece
		}
		if x.typ != y.typ {
			return x.typ < y.typ
		}
		return x.axis < y.axis
	})
	var done []*animInfo
	for _, ai := range a.anims {
		p := &a.Pieces[ai.piece]
		var fin bool
		switch ai.typ {
		case AMove:
			fin = moveToward(&p.Pos[ai.axis], ai.dest, ai.speed/tickRate)
		case ATurn:
			p.Rot[ai.axis] = clampRad(p.Rot[ai.axis])
			fin = turnToward(&p.Rot[ai.axis], ai.dest, ai.speed/tickRate)
		case ASpin:
			p.Rot[ai.axis] = clampRad(p.Rot[ai.axis])
			fin = doSpin(&p.Rot[ai.axis], ai.dest, &ai.speed, ai.accel, tickRate)
		case AScale:
			fin = moveToward(&p.Scale, ai.dest, ai.speed/tickRate)
		}
		ai.done = ai.done || fin
		if ai.done && ai.hasWaiting {
			done = append(done, ai)
		}
	}
	kept := a.anims[:0]
	for _, ai := range a.anims {
		if !ai.done {
			kept = append(kept, ai)
		}
	}
	a.anims = kept
	for _, ai := range done {
		if a.OnAnimFinished != nil {
			a.OnAnimFinished(ai.typ, ai.piece, ai.axis)
		}
	}
}

func (a *Animator) HasAnims() bool { return len(a.anims) > 0 }
