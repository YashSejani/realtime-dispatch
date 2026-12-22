// Package db embeds the SQL migrations so the server binary can run them on boot.
package db

import "embed"

//go:embed migrations/*.sql
var Migrations embed.FS
