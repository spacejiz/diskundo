package ui

import (
	"reflect"
	"testing"
)

func TestParseSelection(t *testing.T) {
	def := []int{1, 2}
	cases := []struct {
		in   string
		want []int
		err  bool
	}{
		{"", def, false},
		{"all", []int{1, 2, 3, 4, 5}, false},
		{"none", nil, false},
		{"1,3-4", []int{1, 3, 4}, false},
		{"4 2 2", []int{2, 4}, false},
		{"0-2", nil, true},
		{"6", nil, true},
		{"3-1", nil, true},
		{"x", nil, true},
	}
	for _, c := range cases {
		got, err := ParseSelection(c.in, 5, def)
		if (err != nil) != c.err || (!c.err && !reflect.DeepEqual(got, c.want)) {
			t.Errorf("ParseSelection(%q) = %v, %v; want %v (err=%v)", c.in, got, err, c.want, c.err)
		}
	}
	if s := FormatSelection([]int{1, 2, 3, 5, 7, 8}); s != "1-3,5,7-8" {
		t.Errorf("FormatSelection = %q", s)
	}
}

func TestHumanBytes(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 999: "999 B", 1000: "1.0 kB", 1_500_000: "1.5 MB", 3_200_000_000: "3.2 GB"} {
		if got := HumanBytes(n); got != want {
			t.Errorf("HumanBytes(%d) = %q, want %q", n, got, want)
		}
	}
}
