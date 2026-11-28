package webassets

import "embed"

// FS embeds HTML templates and static assets into the single binary.
//
//go:embed templates/*.html static/*
var FS embed.FS
