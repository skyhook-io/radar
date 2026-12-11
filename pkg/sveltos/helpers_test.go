package sveltos

import "testing"

func TestNestedInt64Float64(t *testing.T) {
	obj := map[string]any{"integer": float64(3), "fractional": float64(3.5)}
	if got, ok := nestedInt64(obj, "integer"); got != 3 || !ok {
		t.Fatalf("integer = (%d, %v), want (3, true)", got, ok)
	}
	if got, ok := nestedInt64(obj, "fractional"); got != 0 || ok {
		t.Fatalf("fractional = (%d, %v), want (0, false)", got, ok)
	}
}
