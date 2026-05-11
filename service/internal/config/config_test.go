package config

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestLoad_Defaults confirms a minimal valid env produces the documented
// defaults. The env-only path (no yaml) exercises layer 1 (defaults) +
// layer 4 (real env).
func TestLoad_Defaults(t *testing.T) {
	setEnv(t, validEnv())
	cfg := mustLoadNoYAML(t)

	if cfg.Server.ListenAddr != ":8080" {
		t.Errorf("default Server.ListenAddr = %q", cfg.Server.ListenAddr)
	}
	if cfg.Auth.AccessTTL != 15*time.Minute {
		t.Errorf("default Auth.AccessTTL = %v", cfg.Auth.AccessTTL)
	}
	if cfg.Auth.RefreshTTL != 7*24*time.Hour {
		t.Errorf("default Auth.RefreshTTL = %v", cfg.Auth.RefreshTTL)
	}
	if cfg.Auth.BcryptCost != 12 {
		t.Errorf("default Auth.BcryptCost = %d", cfg.Auth.BcryptCost)
	}
	if cfg.Tx.ConfirmEvery != 5*time.Second {
		t.Errorf("default Tx.ConfirmEvery = %v", cfg.Tx.ConfirmEvery)
	}
	if cfg.Etherscan.ChainID != 11155111 {
		t.Errorf("default Etherscan.ChainID = %d", cfg.Etherscan.ChainID)
	}
	kek, err := cfg.MasterKEKBytes()
	if err != nil {
		t.Fatalf("MasterKEKBytes: %v", err)
	}
	if len(kek) != 32 {
		t.Errorf("MasterKEK length = %d, want 32", len(kek))
	}
}

// TestLoad_YAMLOverridesDefaults — layer 2 wins over layer 1.
func TestLoad_YAMLOverridesDefaults(t *testing.T) {
	setEnv(t, validEnv())
	yamlPath := writeTempYAML(t, `
log:
  level: debug
chain:
  rate_limit_rps: 25
tx:
  confirm_every: 1s
`)
	cfg, err := Load(LoadOptions{YAMLPath: yamlPath, DotenvPath: nonexistentPath(t)})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "debug" {
		t.Errorf("yaml override Log.Level = %q, want debug", cfg.Log.Level)
	}
	if cfg.Chain.RateLimitRPS != 25 {
		t.Errorf("yaml override Chain.RateLimitRPS = %d, want 25", cfg.Chain.RateLimitRPS)
	}
	if cfg.Tx.ConfirmEvery != time.Second {
		t.Errorf("yaml override Tx.ConfirmEvery = %v, want 1s", cfg.Tx.ConfirmEvery)
	}
}

// TestLoad_EnvOverridesYAML — layer 4 wins over layer 2.
func TestLoad_EnvOverridesYAML(t *testing.T) {
	env := validEnv()
	env["VENCURA_LOG__LEVEL"] = "warn" // env says warn
	setEnv(t, env)
	yamlPath := writeTempYAML(t, "log:\n  level: debug\n") // yaml says debug
	cfg, err := Load(LoadOptions{YAMLPath: yamlPath, DotenvPath: nonexistentPath(t)})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Log.Level != "warn" {
		t.Errorf("Log.Level = %q, want warn (env beats yaml)", cfg.Log.Level)
	}
}

// TestLoad_NestedDoubleUnderscore — `__` in env var maps to struct nesting.
func TestLoad_NestedDoubleUnderscore(t *testing.T) {
	env := validEnv()
	env["VENCURA_DATABASE__URL"] = "file:custom.db"
	env["VENCURA_CHAIN__RATE_LIMIT_RPS"] = "42"
	env["VENCURA_AUTH__BCRYPT_COST"] = "10"
	setEnv(t, env)
	cfg := mustLoadNoYAML(t)

	if cfg.Database.URL != "file:custom.db" {
		t.Errorf("Database.URL = %q", cfg.Database.URL)
	}
	if cfg.Chain.RateLimitRPS != 42 {
		t.Errorf("Chain.RateLimitRPS = %d", cfg.Chain.RateLimitRPS)
	}
	if cfg.Auth.BcryptCost != 10 {
		t.Errorf("Auth.BcryptCost = %d", cfg.Auth.BcryptCost)
	}
}

// TestLoad_NonVencuraEnvIgnored — anything without the VENCURA_ prefix is
// invisible to the loader.
func TestLoad_NonVencuraEnvIgnored(t *testing.T) {
	env := validEnv()
	setEnv(t, env)
	t.Setenv("DATABASE_URL", "should-be-ignored")  // no prefix, koanf ignores
	t.Setenv("LOG_LEVEL", "should-be-ignored")
	t.Setenv("OTHER_VAR", "x")

	cfg := mustLoadNoYAML(t)
	if strings.Contains(cfg.Database.URL, "should-be-ignored") {
		t.Errorf("non-VENCURA env leaked into Database.URL = %q", cfg.Database.URL)
	}
	if cfg.Log.Level == "should-be-ignored" {
		t.Errorf("non-VENCURA env leaked into Log.Level")
	}
}

// TestLoad_RequiredMissing — Validate() catches required fields.
func TestLoad_RequiredMissing(t *testing.T) {
	tests := []struct {
		name   string
		unset  string
		errSub string
	}{
		{"infura", "VENCURA_CHAIN__INFURA_RPC_URL", "infura_rpc_url"},
		{"kek", "VENCURA_CRYPTO__MASTER_KEK_B64", "master_kek_b64"},
		{"jwt", "VENCURA_AUTH__JWT_SECRET", "jwt_secret"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			delete(env, tc.unset)
			setEnv(t, env)
			_, err := Load(LoadOptions{
				YAMLPath:   nonexistentPath(t),
				DotenvPath: nonexistentPath(t),
			})
			if err == nil || !strings.Contains(err.Error(), tc.errSub) {
				t.Fatalf("err = %v, want containing %q", err, tc.errSub)
			}
		})
	}
}

// TestLoad_BadKEKLength — non-32-byte KEK rejected at Validate.
func TestLoad_BadKEKLength(t *testing.T) {
	env := validEnv()
	env["VENCURA_CRYPTO__MASTER_KEK_B64"] = base64.StdEncoding.EncodeToString([]byte("too-short"))
	setEnv(t, env)
	_, err := Load(LoadOptions{
		YAMLPath:   nonexistentPath(t),
		DotenvPath: nonexistentPath(t),
	})
	if err == nil || !strings.Contains(err.Error(), "32 bytes") {
		t.Fatalf("err = %v, want containing '32 bytes'", err)
	}
}

// TestLoad_BadBcryptCost — out-of-range cost rejected at Validate.
func TestLoad_BadBcryptCost(t *testing.T) {
	env := validEnv()
	env["VENCURA_AUTH__BCRYPT_COST"] = "2"
	setEnv(t, env)
	_, err := Load(LoadOptions{
		YAMLPath:   nonexistentPath(t),
		DotenvPath: nonexistentPath(t),
	})
	if err == nil || !strings.Contains(err.Error(), "bcrypt_cost") {
		t.Fatalf("err = %v, want containing 'bcrypt_cost'", err)
	}
}

// TestLoad_CORSOriginsCSV — comma-list parses correctly.
func TestLoad_CORSOriginsCSV(t *testing.T) {
	env := validEnv()
	env["VENCURA_SERVER__CORS_ORIGINS"] = "https://a.example,https://b.example"
	setEnv(t, env)
	cfg := mustLoadNoYAML(t)
	if len(cfg.Server.CORSOrigins) != 2 ||
		cfg.Server.CORSOrigins[1] != "https://b.example" {
		t.Errorf("CORSOrigins = %v", cfg.Server.CORSOrigins)
	}
}

// ─── helpers ────────────────────────────────────────────────────────────────

// validEnv returns the minimum VENCURA_-prefixed env vars Load needs to
// pass Validate.
func validEnv() map[string]string {
	return map[string]string{
		"VENCURA_CHAIN__INFURA_RPC_URL":  "https://sepolia.example/abc",
		"VENCURA_CRYPTO__MASTER_KEK_B64": base64.StdEncoding.EncodeToString(make([]byte, 32)),
		"VENCURA_AUTH__JWT_SECRET":       strings.Repeat("a", 32),
	}
}

// setEnv installs the given map and unsets every other VENCURA_ var so
// stale leakage from prior tests doesn't bleed in.
func setEnv(t *testing.T, env map[string]string) {
	t.Helper()
	// Unset every known VENCURA_* key first.
	for _, k := range knownEnvKeys() {
		t.Setenv(k, "")
		_ = os.Unsetenv(k) // t.Setenv only sets-then-restores; explicitly unset
	}
	for k, v := range env {
		t.Setenv(k, v)
	}
}

func knownEnvKeys() []string {
	return []string{
		"VENCURA_SERVER__LISTEN_ADDR", "VENCURA_SERVER__CORS_ORIGINS",
		"VENCURA_LOG__LEVEL",
		"VENCURA_DATABASE__URL",
		"VENCURA_CHAIN__INFURA_RPC_URL", "VENCURA_CHAIN__RATE_LIMIT_RPS",
		"VENCURA_CRYPTO__MASTER_KEK_B64",
		"VENCURA_AUTH__JWT_SECRET", "VENCURA_AUTH__ACCESS_TTL",
		"VENCURA_AUTH__REFRESH_TTL", "VENCURA_AUTH__BCRYPT_COST",
		"VENCURA_TX__DROP_AFTER", "VENCURA_TX__CONFIRM_EVERY",
		"VENCURA_ETHERSCAN__API_KEY", "VENCURA_ETHERSCAN__BASE_URL",
		"VENCURA_ETHERSCAN__CHAIN_ID", "VENCURA_ETHERSCAN__RPS",
		"VENCURA_TOKENS__CACHE_TTL",
	}
}

// mustLoadNoYAML calls Load with paths that intentionally don't exist so
// only defaults + real env are exercised.
func mustLoadNoYAML(t *testing.T) *Config {
	t.Helper()
	cfg, err := Load(LoadOptions{
		YAMLPath:   nonexistentPath(t),
		DotenvPath: nonexistentPath(t),
	})
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return cfg
}

func writeTempYAML(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func nonexistentPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "does-not-exist")
}
