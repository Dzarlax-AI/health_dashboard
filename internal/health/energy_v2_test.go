package health

import (
	"math"
	"testing"
)

const eps = 1e-9

func approxEq(t *testing.T, name string, got, want, tol float64) {
	t.Helper()
	if math.Abs(got-want) > tol {
		t.Fatalf("%s: got %g, want %g (±%g)", name, got, want, tol)
	}
}

func TestClampSignedBank(t *testing.T) {
	cases := []struct {
		name     string
		in, want float64
	}{
		{"in_range_zero", 0, 0},
		{"in_range_positive", 73, 73},
		{"in_range_negative", -25, -25},
		{"upper_clamp", 150, 100},
		{"lower_clamp", -200, -50},
		{"upper_boundary", 100, 100},
		{"lower_boundary", -50, -50},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			approxEq(t, c.name, ClampSignedBank(c.in), c.want, eps)
		})
	}
}
