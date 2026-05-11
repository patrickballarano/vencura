// Package logger constructs the application's slog logger.
//
// Production uses JSON for log aggregation; dev uses text for human reading.
// The level is read from the LOG_LEVEL config (debug/info/warn/error).
package logger

import (
	"io"
	"log/slog"
	"os"
	"strings"
)

// New returns a slog.Logger configured for the given level and format.
// format = "json" or "text". An unknown format falls back to text.
func New(level, format string) *slog.Logger {
	return NewWith(os.Stdout, level, format)
}

// NewWith is the testable variant of New that writes to w.
func NewWith(w io.Writer, level, format string) *slog.Logger {
	opts := &slog.HandlerOptions{Level: parseLevel(level)}
	var h slog.Handler
	if strings.EqualFold(format, "json") {
		h = slog.NewJSONHandler(w, opts)
	} else {
		h = slog.NewTextHandler(w, opts)
	}
	return slog.New(h)
}

func parseLevel(s string) slog.Level {
	switch strings.ToLower(s) {
	case "debug":
		return slog.LevelDebug
	case "warn", "warning":
		return slog.LevelWarn
	case "error":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// RedactEmail returns the email with the local part replaced by an asterisk
// per character. Use this in request logging so emails never reach INFO logs.
//
//	alice@example.com → *****@example.com
func RedactEmail(email string) string {
	at := strings.IndexByte(email, '@')
	if at <= 0 {
		return "***"
	}
	return strings.Repeat("*", at) + email[at:]
}
