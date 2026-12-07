package handlers

import "testing"

func TestRankMergeParam(t *testing.T) {
	cases := []struct {
		raw  string
		want bool
	}{
		{"", true},
		{"   ", true},
		{"1", true},
		{"true", true},
		{"TRUE", true},
		{"0", false},
		{" 0 ", false},
		{"false", false},
		{"FALSE", false},
		{"False", false},
	}
	for _, tc := range cases {
		if got := rankMergeParam(tc.raw); got != tc.want {
			t.Fatalf("rankMergeParam(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}
