package main

import (
	"math"
	"testing"
)

func TestVecLiteralParseRoundtrip(t *testing.T) {
	vec := []float32{0.1, -2, 0.5, 1e-06, 999.5}
	lit := vecLiteral(vec)
	got, err := parseVecText(lit)
	if err != nil {
		t.Fatalf("parseVecText(%q): %v", lit, err)
	}
	if len(got) != len(vec) {
		t.Fatalf("roundtrip length = %d, want %d (lit=%q)", len(got), len(vec), lit)
	}
	for i := range vec {
		if math.Abs(float64(got[i]-vec[i])) > 1e-6 {
			t.Errorf("component %d: got %v, want %v", i, got[i], vec[i])
		}
	}
}

func TestParseVecTextEdgeCases(t *testing.T) {
	// empty / whitespace-only input must not panic (regression: old code sliced [:-1] on "")
	for _, s := range []string{"", "   ", "[ ]"} {
		got, err := parseVecText(s)
		if err != nil {
			t.Errorf("parseVecText(%q): unexpected error %v", s, err)
		}
		if len(got) != 0 {
			t.Errorf("parseVecText(%q) = %v, want empty slice", s, got)
		}
	}
	got, err := parseVecText("[1.5,-2.5]")
	if err != nil || len(got) != 2 || got[0] != 1.5 || got[1] != -2.5 {
		t.Errorf("parseVecText([1.5,-2.5]) = %v, %v", got, err)
	}
	if _, err := parseVecText("[1.5,oops]"); err == nil {
		t.Error("parseVecText accepted a non-numeric component")
	}
}

func TestVecLiteralEmpty(t *testing.T) {
	if lit := vecLiteral(nil); lit != "[]" {
		t.Errorf("vecLiteral(nil) = %q, want []", lit)
	}
	got, err := parseVecText(vecLiteral([]float32{}))
	if err != nil || len(got) != 0 {
		t.Errorf("empty vector roundtrip: %v, %v", got, err)
	}
}
