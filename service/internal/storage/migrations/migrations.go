// Package migrations exposes the SQL migration files as an embedded
// filesystem so the binary is self-sufficient on a fresh Fly.io volume.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
