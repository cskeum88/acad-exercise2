// Package web embeds the built screens into the server binary: the user
// screen (web/dist) for the public listener and the admin screen
// (web/dist-admin) for the admin listener only. It also embeds the campus map
// description the screens draw from, so the server uses the same boundary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

//go:embed all:dist-admin
var distAdmin embed.FS

//go:embed src/campus/campus-map.json
var campusMap []byte

// Files returns the built user screen files.
func Files() fs.FS { return sub(dist, "dist") }

// AdminFiles returns the built admin screen files. They are served only on
// the admin listener, never on the public one (architecture.md 4장 조정 1).
func AdminFiles() fs.FS { return sub(distAdmin, "dist-admin") }

// CampusMap returns the campus map description (src/campus/campus-map.json).
// Its boundary tells which bikes stand outside the campus (ops.ParseCampus).
func CampusMap() []byte { return campusMap }

func sub(f embed.FS, dir string) fs.FS {
	s, err := fs.Sub(f, dir)
	if err != nil {
		panic(err)
	}
	return s
}
