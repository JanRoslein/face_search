package main

import "testing"

func TestParseTopK(t *testing.T) {
	cases := []struct {
		in   string
		def  int
		want int
	}{
		{"50", 10, 50},
		{"1", 10, 1},       // lower bound inclusive
		{"1000", 10, 1000}, // upper bound inclusive
		{"", 10, 10},       // empty -> default
		{"abc", 10, 10},    // not a number
		{"0", 10, 10},      // below range
		{"-3", 10, 10},     // negative
		{"1001", 10, 10},   // above range
		{"9.5", 10, 10},    // not an int
		{" 42 ", 10, 10},   // Atoi rejects surrounding spaces
	}
	for _, c := range cases {
		if got := parseTopK(c.in, c.def); got != c.want {
			t.Errorf("parseTopK(%q, %d) = %d, want %d", c.in, c.def, got, c.want)
		}
	}
}
