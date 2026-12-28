// Package db compiles the migrations into the services, so an image always
// carries the schema its code was written for.
package db

import (
	"embed"
	"io/fs"
	"path"
)

//go:embed */migrations/*.sql
var files embed.FS

// Migrations returns the files in db/<service>/migrations.
func Migrations(service string) fs.FS {
	sub, err := fs.Sub(files, path.Join(service, "migrations"))
	if err != nil {
		panic(err)
	}
	return sub
}
