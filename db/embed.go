// Package db holds the SQL migrations embedded into the binary.
package db

import "embed"

// Migrations are applied in file-name order by store.Migrate.
//
//go:embed migrations/*.sql
var Migrations embed.FS
