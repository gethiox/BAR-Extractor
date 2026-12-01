package anim

import "math"

func atan2(y, x float64) float64 { return math.Atan2(y, x) }
func hypot(x, y float64) float64 { return math.Hypot(x, y) }
func pow(x, y float64) float64 {
	r := math.Pow(x, y)
	if math.IsNaN(r) || math.IsInf(r, 0) {
		return 0
	}
	return r
}
func sin(x float64) float64 { return math.Sin(x) }
func cos(x float64) float64 { return math.Cos(x) }
func tan(x float64) float64 {
	r := math.Tan(x)
	if math.IsNaN(r) || math.Abs(r) > 2e6 {
		return 0
	}
	return r
}
func sqrt(x float64) float64 { return math.Sqrt(x) }
