// Package migrations embeds the SQL migrations run by farmd at startup.
package migrations

import "embed"

//go:embed *.sql
var FS embed.FS
