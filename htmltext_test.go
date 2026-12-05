package main

import (
	"strings"
	"testing"
)

func TestStripHTML(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"plain text", "plain text"},
		{"<p>Hello <b>world</b></p>", "Hello world"},
		{"<p>one</p><p>two</p>", "one\n\ntwo"},
		{"a<br>b", "a\nb"},
		{"<p>x</p><script>alert(1)</script>", "x"},
		{"<ul><li>one</li><li>two</li></ul>", "one\n\ntwo"},
		{"", ""},
	}
	for _, c := range cases {
		if got := stripHTML(c.in); got != c.want {
			t.Errorf("stripHTML(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestWrapText(t *testing.T) {
	// ASCII wraps at spaces.
	got := wrapText("the quick brown fox jumps", 10)
	want := []string{"the quick", "brown fox", "jumps"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Errorf("wrapText ascii = %q, want %q", got, want)
	}

	// Japanese without spaces hard-wraps by rune count.
	got = wrapText("あいうえおかきくけこさしすせそ", 5)
	if len(got) != 3 {
		t.Fatalf("wrapText japanese produced %d lines: %q", len(got), got)
	}
	for _, line := range got {
		if len([]rune(line)) > 5 {
			t.Errorf("line %q exceeds width 5", line)
		}
	}

	// Existing newlines and blank lines are preserved.
	got = wrapText("one\n\ntwo", 20)
	if len(got) != 3 || got[1] != "" {
		t.Errorf("wrapText newlines = %q, want [one '' two]", got)
	}
}
