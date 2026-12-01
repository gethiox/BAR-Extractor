package anim

import (
	"math"
	"math/rand"
	"testing"
)

type m3 [3][3]float64

func mul(a, b m3) m3 {
	var r m3
	for i := 0; i < 3; i++ {
		for j := 0; j < 3; j++ {
			for k := 0; k < 3; k++ {
				r[i][j] += a[i][k] * b[k][j]
			}
		}
	}
	return r
}

func rx(a float64) m3 { c, s := math.Cos(a), math.Sin(a); return m3{{1, 0, 0}, {0, c, -s}, {0, s, c}} }
func ry(a float64) m3 { c, s := math.Cos(a), math.Sin(a); return m3{{c, 0, s}, {0, 1, 0}, {-s, 0, c}} }
func rz(a float64) m3 { c, s := math.Cos(a), math.Sin(a); return m3{{c, -s, 0}, {s, c, 0}, {0, 0, 1}} }

// TestBlenderEulerMatchesEngine checks that the pose channels written to
// Blender (YXZ euler (rx, -rz, ry) on identity-oriented bones) reproduce
// the engine's piece rotation (CQuaternion::FromEulerYPR) exactly.
func TestBlenderEulerMatchesEngine(t *testing.T) {
	// engine -> Blender axis change: (x, y, z) -> (x, -z, y)
	M := m3{{1, 0, 0}, {0, 0, -1}, {0, 1, 0}}
	Mt := m3{{1, 0, 0}, {0, 0, 1}, {0, -1, 0}}
	rnd := rand.New(rand.NewSource(1))
	for i := 0; i < 1000; i++ {
		r := [3]float64{rnd.Float64()*7 - 3.5, rnd.Float64()*7 - 3.5, rnd.Float64()*7 - 3.5}
		q := fromEulerYPR(r)
		var eng m3
		for c := 0; c < 3; c++ {
			var e [3]float64
			e[c] = 1
			v := q.rotate(e)
			for k := 0; k < 3; k++ {
				eng[k][c] = v[k]
			}
		}
		want := mul(mul(M, eng), Mt)
		// Blender euler mode YXZ: R = Rz(Z) * Rx(X) * Ry(Y)
		bx, by, bz := r[0], -r[2], r[1]
		got := mul(mul(rz(bz), rx(bx)), ry(by))
		for a := 0; a < 3; a++ {
			for b := 0; b < 3; b++ {
				if math.Abs(got[a][b]-want[a][b]) > 1e-9 {
					t.Fatalf("mismatch for %v: got %v want %v", r, got, want)
				}
			}
		}
	}
}
