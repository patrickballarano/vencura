// Package config loads VenCura's runtime configuration in three layers:
//
//	defaults  (DefaultConfig in code)
//	    ↓
//	config.yaml  (committed; non-secret runtime knobs)
//	    ↓
//	.env / os.Environ()  (secrets; VENCURA_-prefixed)
//
// Each layer overrides the previous. Env vars use the convention
//
//	VENCURA_<SECTION>__<FIELD>
//
// where `__` (double underscore) maps to a `.` (struct nesting) in the
// config object. Example: VENCURA_DATABASE__URL → Config.Database.URL.
// Anything without the VENCURA_ prefix is ignored entirely.
//
// JSON-schema generation: the //go:generate directive below regenerates
// `service/config-schema.json` from this struct via cmd/configschema. The
// committed config.yaml carries an inline `$schema` reference so editors
// (VSCode YAML LSP, JetBrains) auto-complete + flag typos.
package config

//go:generate go run ../../cmd/configschema -out ../../config-schema.json

import (
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/go-viper/mapstructure/v2"
	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/env"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/providers/structs"
	"github.com/knadh/koanf/v2"
)

// EnvPrefix is the only env-var prefix Load considers. Anything else
// (PATH, HOME, …) is filtered out at the koanf layer.
const EnvPrefix = "VENCURA_"

// Config is the full runtime configuration, organized by bounded context.
// Field tags:
//   - `koanf` — yaml/env key. The same tag is read by the schema generator
//     so the JSON schema's property names match the yaml keys.
//   - `json` — mirrors koanf so generated schema stays consistent.
//   - `jsonschema` — IDE autocomplete enrichment (descriptions, defaults,
//     enums, min/max). Read by github.com/invopop/jsonschema.
type Config struct {
	Server    ServerConfig    `koanf:"server"    json:"server"`
	Log       LogConfig       `koanf:"log"       json:"log"`
	Database  DatabaseConfig  `koanf:"database"  json:"database"`
	Chain     ChainConfig     `koanf:"chain"     json:"chain"`
	Crypto    CryptoConfig    `koanf:"crypto"    json:"crypto"`
	Auth      AuthConfig      `koanf:"auth"      json:"auth"`
	Tx        TxConfig        `koanf:"tx"        json:"tx"`
	Etherscan EtherscanConfig `koanf:"etherscan" json:"etherscan"`
	Tokens    TokensConfig    `koanf:"tokens"    json:"tokens"`
}

// ServerConfig — HTTP listener + CORS.
type ServerConfig struct {
	ListenAddr  string   `koanf:"listen_addr"  json:"listen_addr"  jsonschema:"description=Address the HTTP server binds to,default=:8080"`
	CORSOrigins []string `koanf:"cors_origins" json:"cors_origins" jsonschema:"description=Allowed CORS origins; empty means same-origin only"`
}

// LogConfig — slog level.
type LogConfig struct {
	Level string `koanf:"level" json:"level" jsonschema:"description=slog level,enum=debug,enum=info,enum=warn,enum=error,default=info"`
}

// DatabaseConfig — SQLite connection string.
type DatabaseConfig struct {
	URL string `koanf:"url" json:"url" jsonschema:"description=SQLite DSN (modernc.org/sqlite syntax),default=file:vencura.db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"`
}

// ChainConfig — RPC endpoint + outbound rate limit.
type ChainConfig struct {
	InfuraRPCURL string `koanf:"infura_rpc_url" json:"infura_rpc_url" jsonschema:"description=Sepolia RPC endpoint (Infura/Alchemy/own node) — supply via VENCURA_CHAIN__INFURA_RPC_URL"`
	RateLimitRPS int    `koanf:"rate_limit_rps" json:"rate_limit_rps" jsonschema:"description=Token-bucket rps cap on outbound RPC,default=5,minimum=1"`
}

// CryptoConfig — KEK for envelope encryption. Stored as base64 string;
// MasterKEKBytes() decodes on demand.
type CryptoConfig struct {
	MasterKEKB64 string `koanf:"master_kek_b64" json:"master_kek_b64" jsonschema:"description=Base64-encoded 32-byte master KEK — supply via VENCURA_CRYPTO__MASTER_KEK_B64. Generate with: openssl rand -base64 32"`
}

// AuthConfig — bcrypt + JWT.
//
// Duration fields carry an explicit `type=string` jsonschema override because
// time.Duration is int64 underneath; without the override the schema would
// claim these are integers and editors would red-squiggle the literal "15m"
// the user wrote in yaml.
type AuthConfig struct {
	JWTSecret  string        `koanf:"jwt_secret"  json:"jwt_secret"  jsonschema:"description=HMAC secret for JWT signing — supply via VENCURA_AUTH__JWT_SECRET (>=32 chars)"`
	AccessTTL  time.Duration `koanf:"access_ttl"  json:"access_ttl"  jsonschema:"type=string,description=Access-token lifetime as a Go duration string; e.g. 15m or 1h30m,default=15m"`
	RefreshTTL time.Duration `koanf:"refresh_ttl" json:"refresh_ttl" jsonschema:"type=string,description=Refresh-token lifetime as a Go duration string; e.g. 168h,default=168h"`
	BcryptCost int           `koanf:"bcrypt_cost" json:"bcrypt_cost" jsonschema:"description=bcrypt cost (4-31),default=12,minimum=4,maximum=31"`
}

// TxConfig — confirmation worker tick + dropped-tx threshold.
type TxConfig struct {
	DropAfter    time.Duration `koanf:"drop_after"    json:"drop_after"    jsonschema:"type=string,description=Pending tx → dropped after this Go duration string; e.g. 15m,default=15m"`
	ConfirmEvery time.Duration `koanf:"confirm_every" json:"confirm_every" jsonschema:"type=string,description=ConfirmationWorker tick interval as a Go duration string; e.g. 5s,default=5s"`
}

// EtherscanConfig — V2 unified API for ERC-20 detection.
type EtherscanConfig struct {
	APIKey  string `koanf:"api_key"  json:"api_key"  jsonschema:"description=Etherscan V2 API key (optional). Supply via VENCURA_ETHERSCAN__API_KEY. Without it ERC-20 detection is disabled and only ETH balance shows in the SPA"`
	BaseURL string `koanf:"base_url" json:"base_url" jsonschema:"default=https://api.etherscan.io/v2"`
	ChainID int    `koanf:"chain_id" json:"chain_id" jsonschema:"description=Etherscan chain id (Sepolia = 11155111),default=11155111"`
	RPS     int    `koanf:"rps"      json:"rps"      jsonschema:"description=Outbound rps cap on Etherscan calls,default=5,minimum=1"`
}

// TokensConfig — server-side TTL on the per-wallet token list.
type TokensConfig struct {
	CacheTTL time.Duration `koanf:"cache_ttl" json:"cache_ttl" jsonschema:"type=string,description=How long detected tokens are cached server-side as a Go duration string; e.g. 5m,default=5m"`
}

// DefaultConfig returns a Config populated with every default. The struct
// provider treats it as the bottom layer; later layers override only the
// fields they set. Required-but-empty fields (InfuraRPCURL, MasterKEKB64,
// JWTSecret) intentionally stay zero so Validate() catches them.
func DefaultConfig() *Config {
	return &Config{
		Server: ServerConfig{
			ListenAddr: ":8080",
		},
		Log: LogConfig{
			Level: "info",
		},
		Database: DatabaseConfig{
			URL: "file:vencura.db?_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)",
		},
		Chain: ChainConfig{
			RateLimitRPS: 5,
		},
		Auth: AuthConfig{
			AccessTTL:  15 * time.Minute,
			RefreshTTL: 7 * 24 * time.Hour,
			BcryptCost: 12,
		},
		Tx: TxConfig{
			DropAfter:    15 * time.Minute,
			ConfirmEvery: 5 * time.Second,
		},
		Etherscan: EtherscanConfig{
			BaseURL: "https://api.etherscan.io/v2",
			ChainID: 11155111,
			RPS:     5,
		},
		Tokens: TokensConfig{
			CacheTTL: 5 * time.Minute,
		},
	}
}

// LoadOptions tweaks Load's behavior; the zero value uses sensible defaults.
type LoadOptions struct {
	// YAMLPath is the path to a config.yaml file. Default: "config.yaml"
	// resolved against the process working directory. A missing file is NOT
	// an error — it just means no yaml layer.
	YAMLPath string
	// DotenvPath is the path to a .env file (read into os.Environ before
	// koanf's env layer fires). Default: ".env". Missing file is fine.
	DotenvPath string
}

// Load builds the layered config. The order is:
//
//  1. DefaultConfig()        (bottom)
//  2. config.yaml            (overrides defaults if present)
//  3. .env file              (read into os.Environ; only VENCURA_-prefixed used)
//  4. real os.Environ()      (top — orchestrator-set vars beat .env)
//
// Validate() runs after all layers are applied.
func Load(opts ...LoadOptions) (*Config, error) {
	o := LoadOptions{YAMLPath: "config.yaml", DotenvPath: ".env"}
	if len(opts) > 0 {
		if opts[0].YAMLPath != "" {
			o.YAMLPath = opts[0].YAMLPath
		}
		if opts[0].DotenvPath != "" {
			o.DotenvPath = opts[0].DotenvPath
		}
	}

	k := koanf.New(".")

	// Layer 1: defaults from the typed struct. The struct provider walks the
	// `koanf:"..."` tags, so the same names that drive yaml + env apply here.
	if err := k.Load(structs.Provider(DefaultConfig(), "koanf"), nil); err != nil {
		return nil, fmt.Errorf("config: load defaults: %w", err)
	}

	// Layer 2: config.yaml. Missing file is intentionally fine — production
	// can run from defaults + env alone.
	if err := k.Load(file.Provider(o.YAMLPath), yaml.Parser()); err != nil {
		if !errors.Is(err, fs.ErrNotExist) && !isNotExist(err) {
			return nil, fmt.Errorf("config: load %s: %w", o.YAMLPath, err)
		}
	}

	// Layer 3: .env file. Read into os.Environ via the small loader below
	// (orchestrator-set vars are not overwritten — see LoadDotenv).
	if err := LoadDotenv(o.DotenvPath); err != nil {
		return nil, fmt.Errorf("config: dotenv %s: %w", o.DotenvPath, err)
	}

	// Layer 4: VENCURA_-prefixed env vars. Anything else is ignored.
	// Transformer maps `VENCURA_AUTH__JWT_SECRET` → `auth.jwt_secret`,
	// which koanf splits on `.` to walk the nested struct.
	if err := k.Load(env.Provider(EnvPrefix, ".", envKey), nil); err != nil {
		return nil, fmt.Errorf("config: load env: %w", err)
	}

	cfg := &Config{}
	if err := k.UnmarshalWithConf("", cfg, koanf.UnmarshalConf{
		Tag: "koanf",
		DecoderConfig: &mapstructure.DecoderConfig{
			DecodeHook: mapstructure.ComposeDecodeHookFunc(
				mapstructure.StringToTimeDurationHookFunc(), // "15m" → time.Duration
				mapstructure.StringToSliceHookFunc(","),     // "a,b" → []string
			),
			WeaklyTypedInput: true, // string env vars → ints/bools without fuss
			Result:           cfg,
		},
	}); err != nil {
		return nil, fmt.Errorf("config: unmarshal: %w", err)
	}

	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// envKey transforms a raw env-var name to a koanf key.
//
//	VENCURA_AUTH__JWT_SECRET → auth.jwt_secret
//	VENCURA_DATABASE__URL    → database.url
//	VENCURA_CHAIN__RATE_LIMIT_RPS → chain.rate_limit_rps
func envKey(s string) string {
	s = strings.TrimPrefix(s, EnvPrefix)
	s = strings.ToLower(s)
	return strings.ReplaceAll(s, "__", ".")
}

// isNotExist mirrors fs.ErrNotExist matching for older error types that
// don't wrap correctly. file.Provider sometimes returns *fs.PathError.
func isNotExist(err error) bool {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return errors.Is(pe.Err, fs.ErrNotExist) || os.IsNotExist(pe.Err)
	}
	return os.IsNotExist(err)
}

// Validate enforces required fields and value-range invariants. Run by Load
// after all layers are merged; can be called independently in tests.
func (c *Config) Validate() error {
	if c.Chain.InfuraRPCURL == "" {
		return errors.New("config: chain.infura_rpc_url is required (set VENCURA_CHAIN__INFURA_RPC_URL)")
	}
	if c.Crypto.MasterKEKB64 == "" {
		return errors.New("config: crypto.master_kek_b64 is required (set VENCURA_CRYPTO__MASTER_KEK_B64)")
	}
	if _, err := c.MasterKEKBytes(); err != nil {
		return fmt.Errorf("config: crypto.master_kek_b64: %w", err)
	}
	if len(c.Auth.JWTSecret) < 32 {
		return errors.New("config: auth.jwt_secret must be at least 32 chars (set VENCURA_AUTH__JWT_SECRET)")
	}
	if c.Auth.BcryptCost < 4 || c.Auth.BcryptCost > 31 {
		return fmt.Errorf("config: auth.bcrypt_cost out of range: %d (expected 4..31)", c.Auth.BcryptCost)
	}
	if c.Chain.RateLimitRPS < 1 {
		return fmt.Errorf("config: chain.rate_limit_rps must be >= 1, got %d", c.Chain.RateLimitRPS)
	}
	return nil
}

// MasterKEKBytes decodes the base64 KEK string. The KEK is held as a string
// in the config object so it can round-trip through yaml/env, and decoded
// here on demand. Result is exactly 32 bytes; non-32-byte values are an
// error so envelope encryption can rely on the AES-256 invariant.
func (c *Config) MasterKEKBytes() ([]byte, error) {
	if c.Crypto.MasterKEKB64 == "" {
		return nil, errors.New("master_kek_b64 not set")
	}
	b, err := base64.StdEncoding.DecodeString(c.Crypto.MasterKEKB64)
	if err != nil {
		return nil, fmt.Errorf("invalid base64: %w", err)
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("expected 32 bytes after decoding, got %d", len(b))
	}
	return b, nil
}
