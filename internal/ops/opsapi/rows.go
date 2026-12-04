package opsapi

import (
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// rowToMap is pgx.RowToMap with UUIDs as strings. pgx decodes a uuid
// column into [16]byte when the target is any, which JSON writes as an array
// of numbers: the console then can't use the id (for example to open a
// partner, a user or a store).
func rowToMap(row pgx.CollectableRow) (map[string]any, error) {
	m, err := pgx.RowToMap(row)
	if err != nil {
		return m, err
	}
	for k, v := range m {
		m[k] = jsonValue(v)
	}
	return m, nil
}

func jsonValue(v any) any {
	switch x := v.(type) {
	case [16]byte:
		return uuid.UUID(x).String()
	case []any:
		for i := range x {
			x[i] = jsonValue(x[i])
		}
		return x
	}
	return v
}
