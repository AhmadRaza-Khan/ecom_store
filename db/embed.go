// Package db embeds the SQL migrations and bootstrap scripts so cmd/migrate and
// tests use exactly the files in this directory.
package db

import "embed"

// Migrations holds goose migrations under "migrations/".
//
//go:embed migrations/*.sql
var Migrations embed.FS

// RolesSQL creates the database roles for local dev and tests. Production roles
// are provisioned by Terraform with real secrets.
//
//go:embed bootstrap/roles.sql
var RolesSQL string
