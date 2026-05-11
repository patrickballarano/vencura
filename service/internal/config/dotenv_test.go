package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLoadDotenv_BasicAndQuotes(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	body := "" +
		"# a comment\n" +
		"\n" +
		"PLAIN=hello\n" +
		"WITH_PARENS=file:db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)\n" +
		"DOUBLE_QUOTED=\"with spaces\"\n" +
		"SINGLE_QUOTED='with $shell stuff'\n"
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"PLAIN", "WITH_PARENS", "DOUBLE_QUOTED", "SINGLE_QUOTED"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	if err := LoadDotenv(p); err != nil {
		t.Fatal(err)
	}
	tests := map[string]string{
		"PLAIN":         "hello",
		"WITH_PARENS":   "file:db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)",
		"DOUBLE_QUOTED": "with spaces",
		"SINGLE_QUOTED": "with $shell stuff",
	}
	for k, want := range tests {
		if got := os.Getenv(k); got != want {
			t.Errorf("%s = %q, want %q", k, got, want)
		}
	}
}

func TestLoadDotenv_ExistingEnvWins(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	_ = os.WriteFile(p, []byte("KEY=fromfile\n"), 0o600)

	t.Setenv("KEY", "fromenv")
	if err := LoadDotenv(p); err != nil {
		t.Fatal(err)
	}
	if got := os.Getenv("KEY"); got != "fromenv" {
		t.Errorf("orchestrator value should win, got %q", got)
	}
}

func TestLoadDotenv_MissingFileIsOK(t *testing.T) {
	if err := LoadDotenv(filepath.Join(t.TempDir(), "nope.env")); err != nil {
		t.Errorf("missing file should not error, got %v", err)
	}
}

func TestLoadDotenv_Malformed(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, ".env")
	_ = os.WriteFile(p, []byte("no_equals_sign\n"), 0o600)
	if err := LoadDotenv(p); err == nil {
		t.Error("expected malformed-line error")
	}
}
