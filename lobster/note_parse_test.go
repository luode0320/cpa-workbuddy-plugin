package main

import "testing"

func TestParseNoteCredits(t *testing.T) {
	cases := []struct {
		note string
		want float64
		ok   bool
	}{
		{"龙虾 · 剩余 1234 积分", 1234, true},
		{"龙虾 · 剩余 12.5 积分", 12.5, true},
		{"龙虾 · 剩余 0 积分", 0, true},
		{"", 0, false},
		{"随便写的备注", 0, false},
		{"剩余 积分", 0, false},
		{"剩余 abc 积分", 0, false},
	}
	for _, c := range cases {
		got, ok := parseNoteCredits(c.note)
		if ok != c.ok {
			t.Fatalf("parseNoteCredits(%q) ok = %v, want %v", c.note, ok, c.ok)
		}
		if ok && got != c.want {
			t.Fatalf("parseNoteCredits(%q) = %v, want %v", c.note, got, c.want)
		}
	}
}
