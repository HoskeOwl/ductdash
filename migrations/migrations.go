// Package migrations хранит пронумерованные SQL-миграции, вшитые в бинарник.
package migrations

import "embed"

// FS содержит файлы вида 0001_name.sql. Номер файла — версия схемы в PRAGMA user_version.
//
//go:embed *.sql
var FS embed.FS
