package safe

import (
	"strings"
	"testing"
)

func TestSanitizeTextStripsControlsAndBiDi(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"ansi color", "\x1b[31mred\x1b[0m", "red"},
		{"osc title", "\x1b]0;title\x07ok", "ok"},
		{"c1 control", "a\u0085b\u009fc", "abc"},
		{"bidi override", "abc\u202edef", "abcdef"},
		{"zero width", "a\u200bb\u200dc", "abc"},
		{"newline folded", "line1\nline2", "line1 line2"},
		{"tab folded", "a\tb", "a b"},
		{"html preserved", "<b>x</b>", "<b>x</b>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := SanitizeText(tt.in); got != tt.want {
				t.Fatalf("SanitizeText(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestHasInvalidInputAndEffectiveEmpty(t *testing.T) {
	if HasInvalidInput("másca normal") {
		t.Fatal("plain UTF-8 text flagged invalid")
	}
	for _, bad := range []string{"a\x00b", "a\u202eb", "a\u200bb", "bad\xff"} {
		if !HasInvalidInput(bad) {
			t.Fatalf("expected invalid input for %q", bad)
		}
	}
	for _, s := range []string{"", "   \t", "\u200b\u200e", "\u202a \u2069"} {
		if !IsEffectivelyEmpty(s) {
			t.Fatalf("expected effectively empty for %q", s)
		}
	}
	if IsEffectivelyEmpty("marca") {
		t.Fatal("visible text treated as empty")
	}
}

func TestWireEscapeJSON(t *testing.T) {
	in := []byte(`{"t":"a` + "\u0085\u202e\u2028" + `b"}`)
	got := []byte(WireEscapeJSON(in))
	want := `{"t":"a\u0085\u202e\u2028b"}`
	if string(got) != want {
		t.Fatalf("WireEscapeJSON = %s, want %s", got, want)
	}
}

func TestRedact(t *testing.T) {
	tests := []struct {
		name      string
		in        string
		forbidden []string
	}{
		{"bearer", "Authorization: Bearer supersecret123", []string{"supersecret123"}},
		{"bare bearer", "failed with bearer tok_abc.def", []string{"tok_abc.def"}},
		{"bidi before bearer", "Bearer\u202e\u200b s3cr3tValue", []string{"s3cr3tValue"}},
		{"url", "error fetching https://user:pass@example.com/path?token=abc", []string{"example.com", "user:pass", "token=abc"}},
		{"credentials", "dial tcp admin:hunter2@10.0.0.1:443 failed", []string{"admin:hunter2"}},
		{"token assign", "api_key=abcdef123456", []string{"abcdef123456"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out := Redact(tt.in)
			for _, f := range tt.forbidden {
				if strings.Contains(out, f) {
					t.Fatalf("Redact(%q) = %q still contains %q", tt.in, out, f)
				}
			}
		})
	}
}
