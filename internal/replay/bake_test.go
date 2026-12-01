package replay

import (
	"math"
	"math/rand"
	"testing"
)

// Blender euler YXZ: R = Rz(z) * Rx(x) * Ry(y)
func eulerYXZToMat(e [3]float64) [3][3]float64 {
	cx, sx := math.Cos(e[0]), math.Sin(e[0])
	cy, sy := math.Cos(e[1]), math.Sin(e[1])
	cz, sz := math.Cos(e[2]), math.Sin(e[2])
	rx := [3][3]float64{{1, 0, 0}, {0, cx, -sx}, {0, sx, cx}}
	ry := [3][3]float64{{cy, 0, sy}, {0, 1, 0}, {-sy, 0, cy}}
	rz := [3][3]float64{{cz, -sz, 0}, {sz, cz, 0}, {0, 0, 1}}
	return mm(rz, mm(rx, ry))
}

func mm(a, b [3][3]float64) (o [3][3]float64) {
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			for k := 0; k < 3; k++ {
				o[i][j] += a[i][k] * b[k][j]
			}
		}
	}
	return
}

func quatMat(q [4]float64) [3][3]float64 {
	w, x, y, z := q[0], q[1], q[2], q[3]
	return [3][3]float64{
		{1 - 2*(y*y+z*z), 2 * (x*y - w*z), 2 * (x*z + w*y)},
		{2 * (x*y + w*z), 1 - 2*(x*x+z*z), 2 * (y*z - w*x)},
		{2 * (x*z - w*y), 2 * (y*z + w*x), 1 - 2*(x*x+y*y)},
	}
}

func TestQuatToEulerYXZ(t *testing.T) {
	rng := rand.New(rand.NewSource(3))
	for i := 0; i < 2000; i++ {
		q := [4]float64{rng.NormFloat64(), rng.NormFloat64(), rng.NormFloat64(), rng.NormFloat64()}
		l := math.Sqrt(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3])
		for k := range q {
			q[k] /= l
		}
		e := quatToEulerYXZ(q)
		a, b := quatMat(q), eulerYXZToMat(e)
		for r := 0; r < 3; r++ {
			for c := 0; c < 3; c++ {
				if math.Abs(a[r][c]-b[r][c]) > 1e-6 {
					t.Fatalf("q=%v e=%v: mismatch %v vs %v", q, e, a, b)
				}
			}
		}
	}
}

func TestSingleAxisTurnsStaySingleAxis(t *testing.T) {
	// an engine turn about the up axis (y) must become a Blender z rotation only
	for _, ang := range []float64{0.3, -1.2, 2.5} {
		qe := [4]float64{math.Cos(ang / 2), 0, math.Sin(ang / 2), 0} // engine y axis
		v := cvt([3]float64{qe[1], qe[2], qe[3]})
		e := quatToEulerYXZ([4]float64{qe[0], v[0], v[1], v[2]})
		if math.Abs(e[0]) > 1e-9 || math.Abs(e[1]) > 1e-9 || math.Abs(e[2]-ang) > 1e-9 {
			t.Fatalf("turn %v about y -> %v", ang, e)
		}
	}
}

func TestUnwrapEuler(t *testing.T) {
	// a spinning piece: angles grow past pi without jumps
	var seq [][]float64
	for i := 0; i < 50; i++ {
		a := float64(i) * 0.4
		q := [4]float64{math.Cos(a / 2), 0, 0, math.Sin(a / 2)}
		e := quatToEulerYXZ(q)
		seq = append(seq, e[:])
	}
	unwrapEuler(seq)
	for i, e := range seq {
		if math.Abs(e[2]-float64(i)*0.4) > 1e-6 {
			t.Fatalf("step %d: z=%v want %v", i, e[2], float64(i)*0.4)
		}
	}
}

func TestReduceLinear(t *testing.T) {
	k := keyed{}
	for i := 0; i <= 100; i++ {
		v := float64(i) * 0.5
		if i > 50 {
			v = 25 - float64(i-50)*0.25
		}
		k.frames = append(k.frames, float64(i))
		k.vals = append(k.vals, []float64{v})
	}
	r := reduce(k, 1e-6)
	if len(r.frames) != 3 {
		t.Fatalf("expected 3 keys for two linear segments, got %d (%v)", len(r.frames), r.frames)
	}
}
