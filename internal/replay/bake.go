package replay

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/gethiox/BAR-Extractor/internal/scene"
)

// BakeOptions control how recorded engine state becomes Blender keyframes.
type BakeOptions struct {
	Scale      float64 // Blender units per elmo
	FPS        int     // scene frame rate (game runs at 30 Hz)
	MapX       float64 // map size in elmos (for centering)
	MapZ       float64
	TolLoc     float64 // keyframe reduction tolerance, Blender units
	TolRot     float64 // quaternion component tolerance
	Interp     string  // LINEAR | BEZIER
	From, To   int     // game frame window (inclusive); To < 0 = everything
	MinLife    int     // skip unit lives shorter than this (frames)
	NoFeatures bool
	Focus      *[3]float64 // x, z, radius (elmos) to frame; nil = busiest area
	Region     *[4]float64 // recording region (elmos, with margin), nil = whole map
}

// Quality presets for keyframe reduction.
func QualityTolerances(q string) (loc, rot float64, err error) {
	switch q {
	case "full":
		return 0, 0, nil
	case "high":
		return 0.0005, 0.0002, nil
	case "medium":
		return 0.002, 0.001, nil
	case "low":
		return 0.01, 0.004, nil
	}
	return 0, 0, fmt.Errorf("unknown quality %q (full, high, medium, low)", q)
}

// PieceRest gives the rest offset (engine space, relative to parent) of
// each piece of a unit model, by piece name.
type PieceRest map[string][3]float64

type BakeManifest struct {
	Version     int                 `json:"version"`
	Blob        string              `json:"blob"`
	FPS         int                 `json:"fps"`
	Step        float64             `json:"step"` // blender frames per game frame
	FrameStart  int                 `json:"frame_start"`
	FrameEnd    int                 `json:"frame_end"`
	GameFirst   int                 `json:"game_first"`
	Scale       float64             `json:"scale"`
	MapX        float64             `json:"map_x"`
	MapZ        float64             `json:"map_z"`
	Interp      string              `json:"interp"`
	Teams       map[string]BakeTeam `json:"teams"`
	Defs        map[string]*BakeDef `json:"defs"`
	Units       []*BakeUnit         `json:"units"`
	FX          []*FXPool           `json:"fx,omitempty"`
	Features    []*BakeFeature      `json:"features,omitempty"`
	WreckBlends map[string]string   `json:"wreck_blends,omitempty"`
	Nano        []*BakeNano         `json:"nano,omitempty"`
	Extra       map[string]any      `json:"extra,omitempty"`
	Camera      *BakeCamera         `json:"camera,omitempty"`
	// Region (Blender x1,y1,x2,y2) the recording was limited to: only map
	// features inside it are replaced by recorded ones.
	Region *[4]float64 `json:"region,omitempty"`
}

type BakeTeam struct {
	Color [3]float32 `json:"color"`
	Ally  int        `json:"ally"`
	Name  string     `json:"name"`
	Side  string     `json:"side"`
}

type BakeDef struct {
	Blend  string   `json:"blend"`
	Pieces []string `json:"pieces"`
	Count  int      `json:"count"`
}

// Channel holds keyframes per component. C has the value of every
// component (the constant for components without keys); K lists the
// keyed components as (component index, frames, values).
type Channel struct {
	C []float32   `json:"c"`
	K []ChannelKF `json:"k,omitempty"`
}

type ChannelKF struct {
	I int           `json:"i"`
	F scene.BlobRef `json:"f"`
	V scene.BlobRef `json:"v"`
}

type BakeBone struct {
	Bone string   `json:"b"`
	Loc  *Channel `json:"l,omitempty"`
	Rot  *Channel `json:"r,omitempty"` // euler YXZ (engine turn axes)
}

type BakeUnit struct {
	Name    string      `json:"n"`
	Def     string      `json:"d"`
	ID      int         `json:"id"`
	Team    int         `json:"t"`
	TeamChg [][2]int    `json:"tc,omitempty"` // blender frame, team
	Start   float64     `json:"s"`
	End     float64     `json:"e"` // -1: alive at the end
	Died    bool        `json:"x,omitempty"`
	Loc     *Channel    `json:"l"`
	Rot     *Channel    `json:"r"`
	Bones   []*BakeBone `json:"b,omitempty"`
	Build   *Channel    `json:"bp,omitempty"` // build progress 0..1
	Cloak   *Channel    `json:"ck,omitempty"`
	Health  *Channel    `json:"hp,omitempty"`
	Shield  *Channel    `json:"sh,omitempty"` // shield strength 0..1 (0 = down)
	ShieldR float64     `json:"shr,omitempty"`
	Carrier []int       `json:"tr,omitempty"` // transporter ids while carried
}

type keyed struct {
	frames []float64
	vals   [][]float64
}

type baker struct {
	opt  BakeOptions
	blob *scene.Blob
	step float64
	f0   int
}

func (b *baker) bf(gameFrame int) float64 { return 1 + float64(gameFrame-b.f0)*b.step }

// stepToKeys turns "value changed at frame" samples into linear keys: a
// hold key is inserted right before every change so values do not drift
// between sparse samples.
func stepToKeys(frames []int, vals [][]float64, lastFrame int) keyed {
	var k keyed
	for i := range frames {
		if i > 0 && frames[i] > frames[i-1]+1 {
			k.frames = append(k.frames, float64(frames[i]-1))
			k.vals = append(k.vals, vals[i-1])
		}
		k.frames = append(k.frames, float64(frames[i]))
		k.vals = append(k.vals, vals[i])
	}
	if n := len(frames); n > 0 && lastFrame > frames[n-1] {
		k.frames = append(k.frames, float64(lastFrame))
		k.vals = append(k.vals, vals[n-1])
	}
	return k
}

// reduce drops keys that linear interpolation reproduces within tol
// (max abs component error).
func reduce(k keyed, tol float64) keyed {
	n := len(k.frames)
	if n <= 2 {
		return k
	}
	var out keyed
	out.frames = append(out.frames, k.frames[0])
	out.vals = append(out.vals, k.vals[0])
	a := 0
	for {
		// extend the segment from a as far as possible
		j := a + 2
		for ; j < n; j++ {
			ok := true
			fa, fj := k.frames[a], k.frames[j]
			for m := a + 1; m < j && ok; m++ {
				t := (k.frames[m] - fa) / (fj - fa)
				for c := range k.vals[m] {
					v := k.vals[a][c] + (k.vals[j][c]-k.vals[a][c])*t
					if math.Abs(v-k.vals[m][c]) > tol {
						ok = false
						break
					}
				}
			}
			if !ok {
				break
			}
		}
		e := j - 1
		out.frames = append(out.frames, k.frames[e])
		out.vals = append(out.vals, k.vals[e])
		if e >= n-1 {
			break
		}
		a = e
	}
	return out
}

func constant(k keyed, tol float64) bool {
	for i := 1; i < len(k.vals); i++ {
		for c := range k.vals[i] {
			if math.Abs(k.vals[i][c]-k.vals[0][c]) > tol {
				return false
			}
		}
	}
	return true
}

func (b *baker) channel(k keyed, tol float64) *Channel {
	if len(k.frames) == 0 {
		return nil
	}
	dim := len(k.vals[0])
	ch := &Channel{C: make([]float32, dim)}
	for c := 0; c < dim; c++ {
		ch.C[c] = float32(k.vals[0][c])
		one := keyed{frames: k.frames, vals: make([][]float64, len(k.vals))}
		for i := range k.vals {
			one.vals[i] = []float64{k.vals[i][c]}
		}
		if constant(one, math.Max(tol, 1e-7)) {
			continue
		}
		t := tol
		if t <= 0 {
			t = 1e-6
		}
		one = reduce(one, t)
		fr := make([]float32, len(one.frames))
		vs := make([]float32, len(one.frames))
		for i := range one.frames {
			fr[i] = float32(1 + (one.frames[i]-float64(b.f0))*b.step)
			vs[i] = float32(one.vals[i][0])
		}
		ch.K = append(ch.K, ChannelKF{I: c, F: b.blob.F32(fr), V: b.blob.F32(vs)})
	}
	return ch
}

// engine (x, y, z) -> Blender (x, -z, y)
func cvt(v [3]float64) [3]float64 { return [3]float64{v[0], -v[2], v[1]} }

// quaternion of a rotation matrix given by its columns
func quatFromCols(x, y, z [3]float64) [4]float64 {
	m00, m10, m20 := x[0], x[1], x[2]
	m01, m11, m21 := y[0], y[1], y[2]
	m02, m12, m22 := z[0], z[1], z[2]
	var w, qx, qy, qz float64
	tr := m00 + m11 + m22
	switch {
	case tr > 0:
		s := math.Sqrt(tr+1) * 2
		w, qx, qy, qz = 0.25*s, (m21-m12)/s, (m02-m20)/s, (m10-m01)/s
	case m00 > m11 && m00 > m22:
		s := math.Sqrt(1+m00-m11-m22) * 2
		w, qx, qy, qz = (m21-m12)/s, 0.25*s, (m01+m10)/s, (m02+m20)/s
	case m11 > m22:
		s := math.Sqrt(1+m11-m00-m22) * 2
		w, qx, qy, qz = (m02-m20)/s, (m01+m10)/s, 0.25*s, (m12+m21)/s
	default:
		s := math.Sqrt(1+m22-m00-m11) * 2
		w, qx, qy, qz = (m10-m01)/s, (m02+m20)/s, (m12+m21)/s, 0.25*s
	}
	l := math.Sqrt(w*w + qx*qx + qy*qy + qz*qz)
	return [4]float64{w / l, qx / l, qy / l, qz / l}
}

// engineRotToBlender converts a rotation given by the engine-space images
// of the model axes (x, y, z) into a Blender quaternion: R_b = C R_e C^-1,
// whose columns are C·x, C·(-z), C·y.
func engineRotToBlender(x, y, z [3]float64) [4]float64 {
	cz := cvt(z)
	return quatFromCols(cvt(x), [3]float64{-cz[0], -cz[1], -cz[2]}, cvt(y))
}

func normalize(v [3]float64) [3]float64 {
	l := math.Sqrt(v[0]*v[0] + v[1]*v[1] + v[2]*v[2])
	if l == 0 {
		return v
	}
	return [3]float64{v[0] / l, v[1] / l, v[2] / l}
}

func cross(a, b [3]float64) [3]float64 {
	return [3]float64{a[1]*b[2] - a[2]*b[1], a[2]*b[0] - a[0]*b[2], a[0]*b[1] - a[1]*b[0]}
}

// continuity flips quaternion signs so consecutive keys take the short way.
func continuity(vals [][]float64) {
	for i := 1; i < len(vals); i++ {
		d := 0.0
		for c := 0; c < 4; c++ {
			d += vals[i][c] * vals[i-1][c]
		}
		if d < 0 {
			for c := 0; c < 4; c++ {
				vals[i][c] = -vals[i][c]
			}
		}
	}
}

func (b *baker) toWorld(p [3]float32) [3]float64 {
	s := b.opt.Scale
	return [3]float64{(float64(p[0]) - b.opt.MapX/2) * s, -(float64(p[2]) - b.opt.MapZ/2) * s, float64(p[1]) * s}
}

// Bake converts a recording to a bake manifest + blob.
// BakeInput bundles what Bake needs besides the recording.
type BakeInput struct {
	Rest       map[string]PieceRest
	Blends     map[string]string
	FX         map[int]*WeaponFX // nil: no projectiles/explosions
	UnitRadius map[string]float64
	Shields    map[string][2]float64 // unit -> radius (elmos), max power
}

func Bake(rec *Recording, in BakeInput, opt BakeOptions, outJSON, outBlob string) (*BakeManifest, error) {
	rest, blends := in.Rest, in.Blends
	blob, err := scene.NewBlob(outBlob)
	if err != nil {
		return nil, err
	}
	defer blob.Close()
	if opt.FPS <= 0 {
		opt.FPS = 60
	}
	from, to := rec.First, rec.Last
	if opt.From > from {
		from = opt.From
	}
	if opt.To >= 0 && opt.To < to {
		to = opt.To
	}
	b := &baker{opt: opt, blob: blob, step: float64(opt.FPS) / 30.0, f0: from}
	man := &BakeManifest{Version: 1, Blob: outBlob, FPS: opt.FPS, Step: b.step, FrameStart: 1,
		FrameEnd: int(math.Ceil(b.bf(to))), GameFirst: from, Scale: opt.Scale, MapX: opt.MapX, MapZ: opt.MapZ, Interp: opt.Interp,
		Teams: map[string]BakeTeam{}, Defs: map[string]*BakeDef{}, WreckBlends: map[string]string{}}
	if man.Interp == "" {
		man.Interp = "LINEAR"
	}
	for id, t := range rec.Teams {
		man.Teams[fmt.Sprint(id)] = BakeTeam{Color: t.Color, Ally: t.Ally, Name: t.Name, Side: t.Side}
	}
	tolLoc := opt.TolLoc
	tolRot := opt.TolRot
	names := map[string]bool{}
	lifeName := map[*UnitTrack]string{}
	for _, u := range rec.Units {
		end := u.End
		if end < 0 || end > to {
			end = to
		}
		start := u.Start
		if start < from {
			start = from
		}
		if end < start || end-start+1 < opt.MinLife {
			continue
		}
		blend, ok := blends[u.Def.Name]
		if !ok {
			continue // no model exported for this type
		}
		d := man.Defs[u.Def.Name]
		if d == nil {
			d = &BakeDef{Blend: blend, Pieces: u.Def.Pieces}
			man.Defs[u.Def.Name] = d
		}
		d.Count++
		uname := fmt.Sprintf("%s.%d", u.Def.Name, u.ID)
		if names[uname] {
			uname = fmt.Sprintf("%s.%d.%d", u.Def.Name, u.ID, start)
		}
		names[uname] = true
		lifeName[u] = uname
		bu := &BakeUnit{Name: uname, Def: u.Def.Name, ID: u.ID, Team: u.Team,
			Start: b.bf(start), End: -1, Died: u.Died}
		if u.End >= 0 && u.End <= to {
			bu.End = b.bf(u.End)
		}
		for _, tc := range u.TeamChg {
			bu.TeamChg = append(bu.TeamChg, [2]int{int(b.bf(int(tc.Frame))), int(tc.V)})
		}
		// ---- object transform
		var fr []int
		var locs, rots [][]float64
		for _, s := range clipX(u.Xform, start, end) {
			pos := b.toWorld(s.Pos)
			f := [3]float64{float64(s.Front[0]) / 32767, float64(s.Front[1]) / 32767, float64(s.Front[2]) / 32767}
			up := [3]float64{float64(s.Up[0]) / 32767, float64(s.Up[1]) / 32767, float64(s.Up[2]) / 32767}
			f = normalize(f)
			up = normalize(up)
			// engine model x axis = -rightdir = up x front
			xa := normalize(cross(up, f))
			ya := normalize(cross(f, xa))
			q := engineRotToBlender(xa, ya, f)
			fr = append(fr, int(s.Frame))
			locs = append(locs, pos[:])
			rots = append(rots, q[:])
		}
		if len(fr) == 0 {
			continue
		}
		continuity(rots)
		bu.Loc = b.channel(stepToKeys(fr, locs, end), tolLoc)
		bu.Rot = b.channel(stepToKeys(fr, rots, end), tolRot)
		// ---- pieces
		pr := rest[u.Def.Name]
		pieces := make([]int, 0, len(u.Pieces))
		for p := range u.Pieces {
			pieces = append(pieces, p)
		}
		sort.Ints(pieces)
		for _, p := range pieces {
			if p < 1 || p > len(u.Def.Pieces) {
				continue
			}
			name := u.Def.Pieces[p-1]
			off, ok := pr[name]
			if !ok {
				continue
			}
			var pf []int
			var pl, pq [][]float64
			for _, s := range clipP(u.Pieces[p], start, end) {
				t := [3]float64{float64(s.T[0])/32 - off[0], float64(s.T[1])/32 - off[1], float64(s.T[2])/32 - off[2]}
				t = cvt(t)
				for i := range t {
					t[i] *= opt.Scale
				}
				w := float64(s.Q[0]) / 32767
				qv := cvt([3]float64{float64(s.Q[1]) / 32767, float64(s.Q[2]) / 32767, float64(s.Q[3]) / 32767})
				e := quatToEulerYXZ([4]float64{w, qv[0], qv[1], qv[2]})
				pf = append(pf, int(s.Frame))
				pl = append(pl, t[:])
				pq = append(pq, e[:])
			}
			if len(pf) == 0 {
				continue
			}
			unwrapEuler(pq)
			bb := &BakeBone{Bone: name}
			bb.Loc = b.channel(stepToKeys(pf, pl, end), tolLoc)
			bb.Rot = b.channel(stepToKeys(pf, pq, end), tolRot*2)
			// identity channels need no data at all
			if isZero(bb.Loc) {
				bb.Loc = nil
			}
			if isZero(bb.Rot) {
				bb.Rot = nil
			}
			if bb.Loc != nil || bb.Rot != nil {
				bu.Bones = append(bu.Bones, bb)
			}
		}
		// ---- build progress
		if len(u.Build) > 0 {
			var bf []int
			var bv [][]float64
			for _, s := range u.Build {
				if int(s.Frame) > end {
					break
				}
				bf = append(bf, int(max(int(s.Frame), start)))
				bv = append(bv, []float64{float64(s.V)})
			}
			if len(bf) > 0 && !(len(bf) == 1 && bv[0][0] >= 1) {
				bu.Build = b.channel(stepToKeys(dedupe(bf, bv)), 0.002)
			}
		}
		if sh, ok := in.Shields[u.Def.Name]; ok && sh[0] > 0 && len(u.Shield) > 0 {
			var sf []int
			var sv [][]float64
			for _, x := range u.Shield {
				if int(x.Frame) > end {
					break
				}
				v := 0.0
				if x.On && x.Power > 0 {
					v = 1
					if sh[1] > 0 {
						v = math.Max(0.15, math.Min(1, float64(x.Power)/sh[1]))
					}
				}
				sf = append(sf, max(int(x.Frame), start))
				sv = append(sv, []float64{v})
			}
			if len(sf) > 0 {
				bu.Shield = b.channel(stepToKeys(dedupe(sf, sv)), 0.02)
				bu.ShieldR = sh[0] * opt.Scale
			}
		}
		if len(u.Cloak) > 0 {
			var cf []int
			var cv [][]float64
			for _, c := range u.Cloak {
				if int(c.Frame) > end {
					break
				}
				cf = append(cf, max(int(c.Frame), start))
				cv = append(cv, []float64{float64(c.V)})
			}
			if len(cf) > 0 {
				bu.Cloak = b.channel(stepToKeys(dedupe(cf, cv)), 0.01)
			}
		}
		man.Units = append(man.Units, bu)
	}
	if in.FX != nil {
		man.FX = b.bakeFX(rec, in.FX, in.UnitRadius, from, to)
	}
	man.Nano = b.bakeNano(rec, lifeName, from, to)
	man.Camera = b.camera(rec, from, to, opt.Focus)
	if r := opt.Region; r != nil {
		a := b.toWorld([3]float32{float32(r[0]), 0, float32(r[1])})
		c := b.toWorld([3]float32{float32(r[2]), 0, float32(r[3])})
		man.Region = &[4]float64{math.Min(a[0], c[0]), math.Min(a[1], c[1]), math.Max(a[0], c[0]), math.Max(a[1], c[1])}
	}
	if !opt.NoFeatures {
		man.Features = b.bakeFeatures(rec, from, to)
		for _, f := range man.Features {
			if u := WreckUnit(f.Name); u != "" {
				if p, ok := blends[u]; ok {
					man.WreckBlends[u] = p
				}
			}
		}
	}
	if err := writeJSON(outJSON, man); err != nil {
		return nil, err
	}
	return man, nil
}

// dedupe keeps the last value per frame (clamping to the window can put
// several samples on the same frame).
func dedupe(fr []int, v [][]float64) ([]int, [][]float64, int) {
	var of []int
	var ov [][]float64
	for i := range fr {
		if len(of) > 0 && of[len(of)-1] == fr[i] {
			ov[len(ov)-1] = v[i]
			continue
		}
		of = append(of, fr[i])
		ov = append(ov, v[i])
	}
	last := 0
	if len(of) > 0 {
		last = of[len(of)-1]
	}
	return of, ov, last
}

func isZero(c *Channel) bool {
	if c == nil {
		return true
	}
	if len(c.K) > 0 {
		return false
	}
	for _, v := range c.C {
		if math.Abs(float64(v)) > 1e-5 {
			return false
		}
	}
	return true
}

// clipX returns the samples relevant for [start, end], with the sample
// in effect at start moved to start.
func clipX(s []XformSample, start, end int) []XformSample {
	var out []XformSample
	for i, x := range s {
		if int(x.Frame) > end {
			break
		}
		if int(x.Frame) < start {
			if i+1 < len(s) && int(s[i+1].Frame) <= start {
				continue
			}
			x.Frame = int32(start)
		}
		out = append(out, x)
	}
	return out
}

func clipP(s []PieceSample, start, end int) []PieceSample {
	var out []PieceSample
	for i, x := range s {
		if int(x.Frame) > end {
			break
		}
		if int(x.Frame) < start {
			if i+1 < len(s) && int(s[i+1].Frame) <= start {
				continue
			}
			x.Frame = int32(start)
		}
		out = append(out, x)
	}
	return out
}

func writeJSON(path string, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

type BakeFeature struct {
	ID    int      `json:"id"`
	Name  string   `json:"n"`
	Start float64  `json:"s"`
	End   float64  `json:"e"`
	Loc   *Channel `json:"l"`
	Rot   *Channel `json:"r"`
}

// WreckUnit returns the unit name of a wreck feature ("armpw_dead").
func WreckUnit(name string) string {
	for _, suf := range []string{"_dead", "_heap"} {
		if strings.HasSuffix(name, suf) {
			return strings.TrimSuffix(name, suf)
		}
	}
	return ""
}

func (b *baker) bakeFeatures(rec *Recording, from, to int) []*BakeFeature {
	var out []*BakeFeature
	for _, f := range rec.Features {
		end := f.End
		if end >= 0 && end < from || f.Start > to || len(f.Samples) == 0 {
			continue
		}
		start := max(f.Start, from)
		last := to
		if end >= 0 && end < to {
			last = end
		}
		bf := &BakeFeature{ID: f.ID, Name: f.Name, Start: b.bf(start), End: -1}
		if end >= 0 && end <= to {
			bf.End = b.bf(end)
		}
		var fr []int
		var locs, rots [][]float64
		for i, s := range f.Samples {
			fs := int(s.Frame)
			if fs > last {
				break
			}
			if fs < start {
				if i+1 < len(f.Samples) && int(f.Samples[i+1].Frame) <= start {
					continue
				}
				fs = start
			}
			m := s.M
			x := normalize([3]float64{float64(m[0]), float64(m[1]), float64(m[2])})
			y := normalize([3]float64{float64(m[3]), float64(m[4]), float64(m[5])})
			z := normalize([3]float64{float64(m[6]), float64(m[7]), float64(m[8])})
			q := engineRotToBlender(x, y, z)
			p := b.toWorld([3]float32{m[9], m[10], m[11]})
			fr = append(fr, fs)
			locs = append(locs, p[:])
			rots = append(rots, q[:])
		}
		if len(fr) == 0 {
			continue
		}
		continuity(rots)
		bf.Loc = b.channel(stepToKeys(fr, locs, last), b.opt.TolLoc)
		bf.Rot = b.channel(stepToKeys(fr, rots, last), b.opt.TolRot)
		out = append(out, bf)
	}
	return out
}

// BakeNano is one builder working on one target for a while.
type BakeNano struct {
	Builder string     `json:"b"`
	Piece   string     `json:"p,omitempty"`
	Target  string     `json:"t,omitempty"` // unit object name
	Feature int        `json:"f"`           // feature id (reclaim/resurrect), -1 if none
	Kind    string     `json:"k"`           // build repair reclaim resurrect capture
	Start   float64    `json:"s"`
	End     float64    `json:"e"`
	Color   [3]float32 `json:"c"`
}

func nanoPiece(d *UnitDef) string {
	for _, pref := range []string{"nanoflare", "nano", "beam", "emit", "flare"} {
		for _, p := range d.Pieces {
			if strings.Contains(strings.ToLower(p), pref) {
				return p
			}
		}
	}
	return ""
}

func (b *baker) bakeNano(rec *Recording, lifeName map[*UnitTrack]string, from, to int) []*BakeNano {
	// unit lives by id, to resolve targets at a given frame
	lives := map[int][]*UnitTrack{}
	for _, u := range rec.Units {
		lives[u.ID] = append(lives[u.ID], u)
	}
	lifeAt := func(id, f int) *UnitTrack {
		for _, u := range lives[id] {
			if u.Start <= f && (u.End < 0 || u.End >= f) {
				return u
			}
		}
		return nil
	}
	var out []*BakeNano
	for _, u := range rec.Units {
		bn := lifeName[u]
		if bn == "" || len(u.Worker) == 0 {
			continue
		}
		piece := nanoPiece(u.Def)
		end := u.End
		if end < 0 || end > to {
			end = to
		}
		for i, w := range u.Worker {
			ws := int(w.Frame)
			we := end
			if i+1 < len(u.Worker) {
				we = int(u.Worker[i+1].Frame) - 1
			}
			ws = max(ws, from)
			we = min(we, to)
			if we < ws || w.Cmd == 0 || w.Target < 0 {
				continue
			}
			n := &BakeNano{Builder: bn, Piece: piece, Feature: -1, Start: b.bf(ws), End: b.bf(we)}
			tid := int(w.Target)
			switch {
			case w.Cmd < 0:
				n.Kind = "build"
			case w.Cmd == 40:
				n.Kind = "repair"
			case w.Cmd == 90:
				n.Kind = "reclaim"
			case w.Cmd == 125:
				n.Kind = "resurrect"
			case w.Cmd == 130:
				n.Kind = "capture"
			default:
				continue
			}
			if tid >= rec.MaxUnits {
				n.Feature = tid - rec.MaxUnits
			} else if t := lifeAt(tid, ws); t != nil && lifeName[t] != "" {
				n.Target = lifeName[t]
			} else {
				continue
			}
			switch n.Kind {
			case "reclaim":
				n.Color = [3]float32{0.9, 0.35, 0.15}
			case "resurrect":
				n.Color = [3]float32{0.4, 0.6, 1}
			case "capture":
				n.Color = [3]float32{1, 0.9, 0.3}
			default:
				n.Color = [3]float32{0.2, 1, 0.45}
			}
			out = append(out, n)
		}
	}
	return out
}

// quatToEulerYXZ returns Blender euler angles (x, y, z) for rotation mode
// 'YXZ' (matrix Rz·Rx·Ry). Engine piece turns map onto single axes of this
// order, so turning pieces need one curve and spins stay linear.
func quatToEulerYXZ(q [4]float64) [3]float64 {
	w, x, y, z := q[0], q[1], q[2], q[3]
	l := math.Sqrt(w*w + x*x + y*y + z*z)
	w, x, y, z = w/l, x/l, y/l, z/l
	// rotation matrix entries (row, col)
	m01 := 2 * (x*y - w*z)
	m11 := 1 - 2*(x*x+z*z)
	m20 := 2 * (x*z - w*y)
	m21 := 2 * (y*z + w*x)
	m22 := 1 - 2*(x*x+y*y)
	m00 := 1 - 2*(y*y+z*z)
	m10 := 2 * (x*y + w*z)
	sa := math.Max(-1, math.Min(1, m21))
	a := math.Asin(sa)
	var bta, g float64
	if math.Abs(sa) < 0.99999 {
		bta = math.Atan2(-m20, m22)
		g = math.Atan2(-m01, m11)
	} else {
		// gimbal lock: put everything into z
		bta = 0
		g = math.Atan2(m10, m00)
	}
	return [3]float64{a, bta, g}
}

func wrapNear(v, ref float64) float64 {
	for v-ref > math.Pi {
		v -= 2 * math.Pi
	}
	for v-ref < -math.Pi {
		v += 2 * math.Pi
	}
	return v
}

// unwrapEuler keeps euler sequences continuous: removes 2pi jumps and picks
// the equivalent solution (pi-x, y+pi, z+pi) when it is closer.
func unwrapEuler(e [][]float64) {
	for i := 1; i < len(e); i++ {
		p := e[i-1]
		a := []float64{wrapNear(e[i][0], p[0]), wrapNear(e[i][1], p[1]), wrapNear(e[i][2], p[2])}
		alt := []float64{math.Pi - e[i][0], e[i][1] + math.Pi, e[i][2] + math.Pi}
		alt = []float64{wrapNear(alt[0], p[0]), wrapNear(alt[1], p[1]), wrapNear(alt[2], p[2])}
		da := math.Abs(a[0]-p[0]) + math.Abs(a[1]-p[1]) + math.Abs(a[2]-p[2])
		db := math.Abs(alt[0]-p[0]) + math.Abs(alt[1]-p[1]) + math.Abs(alt[2]-p[2])
		if db < da-1e-9 {
			a = alt
		}
		e[i] = a
	}
}

type BakeCamera struct {
	Target [3]float64 `json:"target"`
	Radius float64    `json:"radius"`
}

// camera frames the busiest place of the window (weapon fire), or the
// requested focus area.
func (b *baker) camera(rec *Recording, from, to int, focus *[3]float64) *BakeCamera {
	var cx, cz, r float64
	if focus != nil {
		cx, cz, r = focus[0], focus[1], focus[2]
	} else {
		hs := FindHotspots(&Recording{Projs: windowProjs(rec, from, to), Units: nil}, max(to-from+1, 30), 768, 1)
		if len(hs) > 0 {
			cx, cz, r = hs[0].X, hs[0].Z, 700
		} else {
			cx, cz, r = float64(rec.MapX)/2, float64(rec.MapZ)/2, float64(max(rec.MapX, rec.MapZ))/2
		}
	}
	// ground height: average of units near the target
	var y, n float64
	for _, u := range rec.Units {
		for _, s := range u.Xform {
			if int(s.Frame) < from || int(s.Frame) > to {
				continue
			}
			dx, dz := float64(s.Pos[0])-cx, float64(s.Pos[2])-cz
			if dx*dx+dz*dz < r*r {
				y += float64(s.Pos[1])
				n++
			}
			break
		}
	}
	if n > 0 {
		y /= n
	}
	t := b.toWorld([3]float32{float32(cx), float32(y), float32(cz)})
	return &BakeCamera{Target: t, Radius: r * b.opt.Scale}
}

func windowProjs(rec *Recording, from, to int) []*ProjTrack {
	var out []*ProjTrack
	for _, p := range rec.Projs {
		if p.Start >= from && p.Start <= to {
			out = append(out, p)
		}
	}
	return out
}
