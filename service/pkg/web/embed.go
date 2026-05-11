// Package web embeds the SPA static files into the binary so VenCura can be
// shipped as a single executable.
package web

import "embed"

//go:embed static/*
var FS embed.FS
