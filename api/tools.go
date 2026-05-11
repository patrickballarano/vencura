//go:build tools

// Package api references its codegen tool here so `go mod tidy` keeps it
// pinned. The build tag prevents this file from being compiled in normal
// builds — it exists purely to make `go run github.com/oapi-codegen/...`
// resolvable from a clean checkout.
package api

import (
	_ "github.com/oapi-codegen/oapi-codegen/v2/cmd/oapi-codegen"
)
