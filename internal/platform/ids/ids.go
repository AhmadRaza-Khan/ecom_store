// Package ids generates primary keys. All primary keys are UUIDv7 (time ordered).
package ids

import (
	"fmt"

	"github.com/google/uuid"
)

// New returns a new UUIDv7. It panics only if the system random source fails.
func New() uuid.UUID {
	return uuid.Must(uuid.NewV7())
}

// Parse parses a UUID string, accepting only the canonical hyphenated form.
func Parse(s string) (uuid.UUID, error) {
	if len(s) != 36 {
		return uuid.Nil, fmt.Errorf("ids: invalid UUID length %d", len(s))
	}
	return uuid.Parse(s)
}
