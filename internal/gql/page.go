package gql

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
)

// Relay pagination: first/after or last/before, at most MaxPage items.
const (
	DefaultPage = 50
	MaxPage     = 250
)

var ErrPage = errors.New("give first or last up to 250, not both")

// Page is a connection request.
type Page struct {
	Limit    int
	Backward bool    // last/before
	Cursor   *Cursor // after (or before, when Backward)
}

// Cursor is a position in a list: the sort value and the id.
type Cursor struct {
	Key string    `json:"k,omitempty"`
	ID  uuid.UUID `json:"i"`
}

func (c Cursor) Encode() string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func DecodeCursor(s string) (*Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil, fmt.Errorf("invalid cursor")
	}
	var c Cursor
	if err := json.Unmarshal(b, &c); err != nil || c.ID == uuid.Nil {
		return nil, fmt.Errorf("invalid cursor")
	}
	return &c, nil
}

// PageOf reads a connection's arguments.
func PageOf(first *int, after *string, last *int, before *string) (Page, error) {
	if first != nil && last != nil {
		return Page{}, ErrPage
	}
	p := Page{Limit: DefaultPage}
	switch {
	case last != nil:
		p.Limit, p.Backward = *last, true
		if before != nil && *before != "" {
			c, err := DecodeCursor(*before)
			if err != nil {
				return p, err
			}
			p.Cursor = c
		}
	default:
		if first != nil {
			p.Limit = *first
		}
		if after != nil && *after != "" {
			c, err := DecodeCursor(*after)
			if err != nil {
				return p, err
			}
			p.Cursor = c
		}
	}
	if p.Limit < 0 || p.Limit > MaxPage {
		return p, ErrPage
	}
	return p, nil
}

// PageInfo of a page.
type PageInfo struct {
	HasNextPage     bool
	HasPreviousPage bool
	StartCursor     *string
	EndCursor       *string
}

// Slice pages through items already loaded (a product's variants, an
// order's lines): cursors are the items' ids.
func Slice[T any](items []T, id func(T) uuid.UUID, p Page) ([]T, []string, PageInfo) {
	start, end := 0, len(items)
	if p.Cursor != nil {
		at := -1
		for i, it := range items {
			if id(it) == p.Cursor.ID {
				at = i
				break
			}
		}
		if at >= 0 {
			if p.Backward {
				end = at
			} else {
				start = at + 1
			}
		}
	}
	var info PageInfo
	if p.Backward {
		if end-start > p.Limit {
			start = end - p.Limit
			info.HasPreviousPage = true
		}
		info.HasNextPage = end < len(items)
	} else {
		if end-start > p.Limit {
			end = start + p.Limit
			info.HasNextPage = true
		}
		info.HasPreviousPage = start > 0
	}
	out := items[start:end]
	cursors := make([]string, len(out))
	for i, it := range out {
		cursors[i] = Cursor{ID: id(it)}.Encode()
	}
	if len(cursors) > 0 {
		info.StartCursor, info.EndCursor = &cursors[0], &cursors[len(cursors)-1]
	}
	return out, cursors, info
}

// Keyset builds the SQL for a page of a table sorted by (sortExpr, id)
// (sortType casts the cursor's sort value: text, int, timestamptz):
// the condition after the cursor, the ORDER BY, and the LIMIT (one more
// than asked, to know if there are more). arg adds a parameter.
func Keyset(p Page, sortExpr, sortType, idExpr string, reverse bool, arg func(any) string) (where, order string, limit int) {
	desc := reverse != p.Backward // walking backward flips the order
	op, dir := ">", "ASC"
	if desc {
		op, dir = "<", "DESC"
	}
	if p.Cursor != nil {
		if sortExpr == idExpr {
			where = idExpr + " " + op + " " + arg(p.Cursor.ID)
		} else {
			where = "(" + sortExpr + ", " + idExpr + ") " + op + " (" + arg(p.Cursor.Key) + "::" + sortType + ", " + arg(p.Cursor.ID) + ")"
		}
	}
	if sortExpr == idExpr {
		order = idExpr + " " + dir
	} else {
		order = sortExpr + " " + dir + ", " + idExpr + " " + dir
	}
	return where, order, p.Limit + 1
}

// Finish trims a keyset page (fetched with Keyset's limit) and builds its
// cursors and page info. key is the item's sort value as text.
func Finish[T any](rows []T, p Page, id func(T) uuid.UUID, key func(T) string) ([]T, []string, PageInfo) {
	more := len(rows) > p.Limit
	if more {
		rows = rows[:p.Limit]
	}
	if p.Backward { // fetched in reverse
		for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
			rows[i], rows[j] = rows[j], rows[i]
		}
	}
	var info PageInfo
	if p.Backward {
		info.HasPreviousPage, info.HasNextPage = more, p.Cursor != nil
	} else {
		info.HasNextPage, info.HasPreviousPage = more, p.Cursor != nil
	}
	cursors := make([]string, len(rows))
	for i, r := range rows {
		c := Cursor{ID: id(r)}
		if key != nil {
			c.Key = key(r)
		}
		cursors[i] = c.Encode()
	}
	if len(cursors) > 0 {
		info.StartCursor, info.EndCursor = &cursors[0], &cursors[len(cursors)-1]
	}
	return rows, cursors, info
}
