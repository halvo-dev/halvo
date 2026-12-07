//go:build tools

// Package deps pins the runtime and test modules of milestone M1 in go.mod
// before the packages that use them exist (TASK-0012, SPEC-0001 D1). The
// build tag keeps this file out of every normal build; go mod tidy still sees
// the imports. Remove an import here once real code imports the package.
package deps

import (
	_ "github.com/coder/websocket"
	_ "github.com/jackc/pgx/v5"
	_ "github.com/moby/moby/api/types/container"
	_ "github.com/moby/moby/client"
	_ "github.com/oapi-codegen/nullable" // TASK-0007: generated OpenAPI types
	_ "github.com/oapi-codegen/runtime"  // TASK-0007: path, query and header parameters
	_ "github.com/pressly/goose/v3"
	_ "github.com/riverqueue/river"
	_ "github.com/riverqueue/river/riverdriver/riverpgxv5"
	_ "github.com/riverqueue/river/rivertype"
	_ "github.com/testcontainers/testcontainers-go"
	_ "github.com/testcontainers/testcontainers-go/modules/postgres"
	_ "golang.org/x/crypto/argon2"
	_ "modernc.org/sqlite"
)
