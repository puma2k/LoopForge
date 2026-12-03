// Package migrations embeds numbered SQL scripts applied at platform boot.
package migrations

import "embed"

// SQL holds every *.sql file in this directory (not seed/).
//
//go:embed *.sql
var SQL embed.FS
