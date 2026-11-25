// Package csvx reads spreadsheet CSVs as merchants actually produce them:
// UTF-8 with or without a BOM, comma or semicolon separated (Excel in many
// locales), with loose quoting.
package csvx

import (
	"bufio"
	"bytes"
	"encoding/csv"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

var ErrEncoding = errors.New("csvx: not UTF-8")

// NormHeader lower-cases and collapses whitespace (and drops a BOM).
func NormHeader(h string) string {
	// Every byte-order mark, wherever it sits (" \ufeff" once normalized
	// starts with one: FuzzReader, 2026-11-25).
	return strings.ToLower(strings.Join(strings.Fields(strings.ReplaceAll(h, "\ufeff", "")), " "))
}

// NewReader skips a UTF-8 BOM, detects ';' separators from the first line and
// rejects non-UTF-8 input (ErrEncoding).
func NewReader(r io.Reader) (*csv.Reader, error) {
	br := bufio.NewReaderSize(r, 64<<10)
	peek, _ := br.Peek(4096)
	head := append([]byte(nil), peek...) // Peek's slice is invalidated by Discard
	if bom := []byte("\ufeff"); bytes.HasPrefix(head, bom) {
		_, _ = br.Discard(len(bom))
		head = head[len(bom):]
	}
	if !validUTF8Prefix(head) {
		return nil, ErrEncoding
	}
	cr := csv.NewReader(br)
	firstLine, _, _ := bytes.Cut(head, []byte("\n"))
	if bytes.Count(firstLine, []byte(";")) > bytes.Count(firstLine, []byte(",")) {
		cr.Comma = ';'
	}
	cr.FieldsPerRecord = -1
	cr.LazyQuotes = true
	return cr, nil
}

// validUTF8Prefix: a peeked buffer may end mid-character.
func validUTF8Prefix(b []byte) bool {
	for i := 0; i < 4 && len(b) > 0; i++ {
		if utf8.Valid(b) {
			return true
		}
		b = b[:len(b)-1]
	}
	return utf8.Valid(b)
}

// Columns maps normalized headers to their index (first occurrence wins).
func Columns(header []string, known map[string]string) map[string]int {
	out := map[string]int{}
	for i, h := range header {
		if f := known[NormHeader(h)]; f != "" {
			if _, dup := out[f]; !dup {
				out[f] = i
			}
		}
	}
	return out
}

// Cell returns the trimmed field i of rec ("" when missing).
func Cell(rec []string, i int) string {
	if i < 0 || i >= len(rec) {
		return ""
	}
	return strings.TrimSpace(rec[i])
}
