// Package migrations holds the numbered SQL migrations embedded in the binary.
package migrations

import "embed"

// FS contains files named like 0001_name.sql. The file number is the schema version in PRAGMA user_version.
//
//go:embed *.sql
var FS embed.FS
