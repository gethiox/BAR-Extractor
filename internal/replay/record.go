package replay

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"sort"
)

// Recording is everything the recorder widget captured, organised per
// object. Samples are only stored when a value changed, so a value holds
// until the next sample.
type Recording struct {
	MapX, MapZ int
	From, To   int // requested frame range
	First      int // first recorded frame
	Last       int // last recorded frame
	Weapons    map[int]string
	Teams      map[int]*RecTeam
	Defs       map[int]*UnitDef
	Units      []*UnitTrack
	Projs      []*ProjTrack
	Features   []*FeatTrack
	MaxUnits   int
}

type RecTeam struct {
	ID, Ally   int
	Color      [3]float32
	Side, Name string
}

type UnitDef struct {
	ID      int
	Name    string
	Pieces  []string
	Parents []string
}

// UnitTrack is one unit life (unit IDs are reused by the engine).
type UnitTrack struct {
	ID        int
	Def       *UnitDef
	Team      int
	TeamChg   []IntSample
	Start     int // first frame the unit exists in the recording
	End       int // last frame (inclusive); -1 while alive at end
	Died      bool
	LeftArea  bool
	Attacker  int
	Xform     []XformSample
	Pieces    map[int][]PieceSample
	Build     []FloatSample
	Worker    []WorkerSample
	Cloak     []IntSample
	Health    []IntSample
	Shield    []ShieldSample
	Transport []IntSample
}

type XformSample struct {
	Frame     int32
	Pos       [3]float32
	Front, Up [3]int16
}

type PieceSample struct {
	Frame int32
	Q     [4]int16 // w x y z * 32767
	T     [3]int16 // elmos * 32
}

type FloatSample struct {
	Frame int32
	V     float32
}

type IntSample struct {
	Frame int32
	V     int32
}

type WorkerSample struct {
	Frame       int32
	Cmd, Target int32
}

type ShieldSample struct {
	Frame int32
	On    bool
	Power float32
}

type ProjTrack struct {
	ID      int
	Weapon  int // weapon def id, -1 for non-weapon projectiles
	Kind    int // 1 weapon, 2 piece (debris)
	Owner   int
	Team    int
	Start   int
	End     int
	Samples []ProjSample
}

type ProjSample struct {
	Frame int32
	Pos   [3]float32
	Vel   [3]float32
}

type FeatTrack struct {
	ID      int
	Name    string
	Start   int
	End     int // -1 if still present
	Samples []FeatSample
}

type FeatSample struct {
	Frame int32
	M     [12]float32 // 3x3 rotation (column major) + translation
}

type recReader struct {
	r   *bufio.Reader
	buf [64]byte
}

func (rr *recReader) n(k int) []byte {
	if _, err := io.ReadFull(rr.r, rr.buf[:k]); err != nil {
		panic(err)
	}
	return rr.buf[:k]
}
func (rr *recReader) u8() byte    { return rr.n(1)[0] }
func (rr *recReader) u16() uint16 { return binary.LittleEndian.Uint16(rr.n(2)) }
func (rr *recReader) u32() uint32 { return binary.LittleEndian.Uint32(rr.n(4)) }
func (rr *recReader) i32() int32  { return int32(rr.u32()) }
func (rr *recReader) f32() float32 {
	return math.Float32frombits(rr.u32())
}
func (rr *recReader) s16() int16 { return int16(rr.u16()) }
func (rr *recReader) str() string {
	l := int(rr.u16())
	b := make([]byte, l)
	if _, err := io.ReadFull(rr.r, b); err != nil {
		panic(err)
	}
	return string(b)
}

// ReadRecording parses a .bxr file written by the recorder widget.
func ReadRecording(path string) (rec *Recording, err error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	rr := &recReader{r: bufio.NewReaderSize(f, 1<<20)}
	defer func() {
		if p := recover(); p != nil {
			if e, ok := p.(error); ok && (errors.Is(e, io.EOF) || errors.Is(e, io.ErrUnexpectedEOF)) {
				// truncated recording (engine killed): keep what we have
				if rec != nil {
					rec.finish()
				}
				err = nil
				return
			}
			panic(p)
		}
	}()
	if string(rr.n(8)) != "BAREXREC" {
		return nil, fmt.Errorf("%s: not a BAR-Extractor recording", path)
	}
	ver := rr.u32()
	if ver != 3 {
		return nil, fmt.Errorf("%s: unsupported recording version %d", path, ver)
	}
	rec = &Recording{Weapons: map[int]string{}, Teams: map[int]*RecTeam{}, Defs: map[int]*UnitDef{}, First: -1, MaxUnits: 32000}
	rec.MapX = int(rr.u32())
	rec.MapZ = int(rr.u32())
	rec.From = int(rr.u32())
	rec.To = int(rr.u32())

	live := map[int]*UnitTrack{}
	projs := map[int]*ProjTrack{}
	feats := map[int]*FeatTrack{}
	frame := int32(0)
	unit := func(id uint32) *UnitTrack { return live[int(id)] }
	for {
		tag, e := rr.r.ReadByte()
		if e == io.EOF {
			break
		}
		switch tag {
		case 'g':
			rec.MaxUnits = int(rr.u32())
		case 'w':
			n := int(rr.u32())
			for i := 0; i < n; i++ {
				id := int(rr.i32())
				rec.Weapons[id] = rr.str()
			}
		case 'F':
			frame = int32(rr.u32())
			if rec.First < 0 {
				rec.First = int(frame)
			}
			rec.Last = int(frame)
		case 'E':
			rec.Last = int(rr.u32())
			rec.finishWith(live, projs, feats)
			return rec, nil
		case 'T':
			t := &RecTeam{ID: int(rr.u32()), Ally: int(rr.u32())}
			t.Color = [3]float32{rr.f32(), rr.f32(), rr.f32()}
			t.Side = rr.str()
			t.Name = rr.str()
			rec.Teams[t.ID] = t
		case 'M':
			d := &UnitDef{ID: int(rr.u32()), Name: rr.str()}
			n := int(rr.u16())
			for i := 0; i < n; i++ {
				d.Pieces = append(d.Pieces, rr.str())
				d.Parents = append(d.Parents, rr.str())
			}
			rec.Defs[d.ID] = d
		case 'C':
			id, def, team := rr.u32(), rr.u32(), rr.u32()
			if old := live[int(id)]; old != nil {
				old.End = int(frame) - 1
			}
			u := &UnitTrack{ID: int(id), Def: rec.Defs[int(def)], Team: int(team), Start: int(frame), End: -1,
				Attacker: -1, Pieces: map[int][]PieceSample{}}
			if u.Def == nil {
				u.Def = &UnitDef{ID: int(def), Name: fmt.Sprintf("unitdef%d", def)}
			}
			live[int(id)] = u
			rec.Units = append(rec.Units, u)
		case 'A':
			id, att := rr.u32(), rr.i32()
			if u := unit(id); u != nil {
				u.Died = true
				u.Attacker = int(att)
			}
		case 'D':
			id, how := rr.u32(), rr.u8()
			if u := unit(id); u != nil {
				u.End = int(frame)
				if how == 1 {
					u.Died = true
				} else if how == 2 {
					u.LeftArea = true
				}
				delete(live, int(id))
			}
		case 'G':
			id, team := rr.u32(), rr.u32()
			if u := unit(id); u != nil {
				u.TeamChg = append(u.TeamChg, IntSample{frame, int32(team)})
			}
		case 'U':
			id := rr.u32()
			s := XformSample{Frame: frame}
			for i := 0; i < 3; i++ {
				s.Pos[i] = rr.f32()
			}
			for i := 0; i < 3; i++ {
				s.Front[i] = rr.s16()
			}
			for i := 0; i < 3; i++ {
				s.Up[i] = rr.s16()
			}
			if u := unit(id); u != nil {
				u.Xform = append(u.Xform, s)
			}
		case 'P':
			id := rr.u32()
			p := int(rr.u16())
			s := PieceSample{Frame: frame}
			for i := 0; i < 4; i++ {
				s.Q[i] = rr.s16()
			}
			for i := 0; i < 3; i++ {
				s.T[i] = rr.s16()
			}
			if u := unit(id); u != nil {
				u.Pieces[p] = append(u.Pieces[p], s)
			}
		case 'B':
			id, v := rr.u32(), rr.f32()
			if u := unit(id); u != nil {
				u.Build = append(u.Build, FloatSample{frame, v})
			}
		case 'W':
			id, cmd, tgt := rr.u32(), rr.i32(), rr.i32()
			if u := unit(id); u != nil {
				u.Worker = append(u.Worker, WorkerSample{frame, cmd, tgt})
			}
		case 'K':
			id, v := rr.u32(), rr.u8()
			if u := unit(id); u != nil {
				u.Cloak = append(u.Cloak, IntSample{frame, int32(v)})
			}
		case 'H':
			id, v := rr.u32(), rr.u8()
			if u := unit(id); u != nil {
				u.Health = append(u.Health, IntSample{frame, int32(v)})
			}
		case 'S':
			id, on, pw := rr.u32(), rr.u8(), rr.f32()
			if u := unit(id); u != nil {
				u.Shield = append(u.Shield, ShieldSample{frame, on != 0, pw})
			}
		case 'L':
			id, tr := rr.u32(), rr.i32()
			if u := unit(id); u != nil {
				u.Transport = append(u.Transport, IntSample{frame, tr})
			}
		case 'J':
			id := int(rr.u32())
			p := &ProjTrack{ID: id, Weapon: int(rr.i32()), Kind: int(rr.u8()), Owner: int(rr.i32()), Team: int(rr.i32()), Start: int(frame), End: -1}
			s := ProjSample{Frame: frame}
			for i := 0; i < 3; i++ {
				s.Pos[i] = rr.f32()
			}
			for i := 0; i < 3; i++ {
				s.Vel[i] = rr.f32()
			}
			p.Samples = append(p.Samples, s)
			if old := projs[id]; old != nil && old.End < 0 {
				old.End = int(frame) - 1
			}
			projs[id] = p
			rec.Projs = append(rec.Projs, p)
		case 'j':
			id := int(rr.u32())
			s := ProjSample{Frame: frame}
			for i := 0; i < 3; i++ {
				s.Pos[i] = rr.f32()
			}
			for i := 0; i < 3; i++ {
				s.Vel[i] = rr.f32()
			}
			if p := projs[id]; p != nil {
				p.Samples = append(p.Samples, s)
			}
		case 'X':
			id := int(rr.u32())
			if p := projs[id]; p != nil {
				p.End = int(frame)
				delete(projs, id)
			}
		case 'Q':
			id := int(rr.u32())
			ft := &FeatTrack{ID: id, Name: rr.str(), Start: int(frame), End: -1}
			s := FeatSample{Frame: frame}
			for i := 0; i < 12; i++ {
				s.M[i] = rr.f32()
			}
			ft.Samples = append(ft.Samples, s)
			if old := feats[id]; old != nil && old.End < 0 {
				old.End = int(frame) - 1
			}
			feats[id] = ft
			rec.Features = append(rec.Features, ft)
		case 'q':
			id := int(rr.u32())
			s := FeatSample{Frame: frame}
			for i := 0; i < 12; i++ {
				s.M[i] = rr.f32()
			}
			if ft := feats[id]; ft != nil {
				ft.Samples = append(ft.Samples, s)
			}
		case 'Z':
			id := int(rr.u32())
			if ft := feats[id]; ft != nil {
				ft.End = int(frame)
				delete(feats, id)
			}
		default:
			return nil, fmt.Errorf("%s: corrupt recording (tag %q at frame %d)", path, tag, frame)
		}
	}
	rec.finishWith(live, projs, feats)
	return rec, nil
}

func (rec *Recording) finish() {}

func (rec *Recording) finishWith(live map[int]*UnitTrack, projs map[int]*ProjTrack, feats map[int]*FeatTrack) {
	sort.SliceStable(rec.Units, func(i, j int) bool { return rec.Units[i].Start < rec.Units[j].Start })
}

// Stats summarises a recording for the CLI.
func (rec *Recording) Stats() string {
	pieces := 0
	for _, u := range rec.Units {
		for _, s := range u.Pieces {
			pieces += len(s)
		}
	}
	return fmt.Sprintf("frames %d-%d, %d unit lives (%d types), %d projectiles, %d features, %d piece samples",
		rec.First, rec.Last, len(rec.Units), len(rec.Defs), len(rec.Projs), len(rec.Features), pieces)
}
