package logger

import (
	"bytes"
	"strings"
	"testing"
)

func TestRedactEmail(t *testing.T) {
	tests := map[string]string{
		"alice@example.com": "*****@example.com",
		"a@b":               "*@b",
		"":                  "***",
		"no-at-sign":        "***",
	}
	for in, want := range tests {
		if got := RedactEmail(in); got != want {
			t.Errorf("RedactEmail(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestNewWith_LevelFiltering(t *testing.T) {
	var buf bytes.Buffer
	l := NewWith(&buf, "warn", "text")
	l.Info("hidden")
	l.Warn("visible")
	out := buf.String()
	if strings.Contains(out, "hidden") {
		t.Errorf("info should be filtered at warn level, got %q", out)
	}
	if !strings.Contains(out, "visible") {
		t.Errorf("warn message missing: %q", out)
	}
}

func TestNewWith_JSONFormat(t *testing.T) {
	var buf bytes.Buffer
	l := NewWith(&buf, "info", "json")
	l.Info("hi", "k", "v")
	out := buf.String()
	if !strings.Contains(out, `"msg":"hi"`) {
		t.Errorf("expected JSON format, got %q", out)
	}
}
