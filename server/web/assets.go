// Package web bundles the production SPA prepared by make build.
package web

import (
	"embed"
	"fmt"
	"io/fs"
)

//go:embed all:static/*
var assets embed.FS

// Dist returns the bundled build; index.html is absent before make build.
func Dist() (fs.FS, error) {
	dist, err := fs.Sub(assets, "static/dist")
	if err != nil {
		return nil, fmt.Errorf("open embedded SPA: %w", err)
	}
	return dist, nil
}
