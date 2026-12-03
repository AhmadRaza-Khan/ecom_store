// Package gql holds what the Admin and Storefront GraphQL APIs share
// (specs-v2/56): global ids, cursors, query cost and depth, errors.
package gql

import (
	"strings"

	"github.com/google/uuid"
)

// GIDPrefix starts every global id: gid://sooquna/Product/{uuid}.
const GIDPrefix = "gid://sooquna/"

func GID(kind string, id uuid.UUID) string { return GIDPrefix + kind + "/" + id.String() }

func GIDString(kind, id string) string { return GIDPrefix + kind + "/" + id }

// ParseGID splits a global id. A bare uuid is accepted too (as REST ids
// are), with kind "".
func ParseGID(s string) (kind string, id uuid.UUID, ok bool) {
	rest, isGID := strings.CutPrefix(s, GIDPrefix)
	if !isGID {
		id, err := uuid.Parse(s)
		return "", id, err == nil
	}
	kind, raw, found := strings.Cut(rest, "/")
	if !found {
		return "", uuid.Nil, false
	}
	raw, _, _ = strings.Cut(raw, "?")
	id, err := uuid.Parse(raw)
	return kind, id, err == nil
}

// IDOf parses a global id that must be of kind (a bare uuid passes).
func IDOf(s, kind string) (uuid.UUID, bool) {
	k, id, ok := ParseGID(s)
	return id, ok && (k == "" || k == kind)
}
