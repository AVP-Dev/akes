package webassets

import "embed"

// FS embeds HTML templates and static assets into the single binary.
//
//go:embed templates/*.html static/* static/fonts/*
var FS embed.FS
