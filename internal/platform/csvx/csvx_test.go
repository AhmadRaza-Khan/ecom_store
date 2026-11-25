package csvx

import (
	"bytes"
	"errors"
	"io"
	"testing"
)

// Imports read files merchants export from anywhere (Excel, Shopify, Google
// Sheets): no file may crash the reader, and header matching is stable.
func FuzzReader(f *testing.F) {
	for _, s := range []string{
		"Handle,Title,Variant Price\ntee,Tee,10\n",
		"\xef\xbb\xbfHandle;Title\r\ntee;\"Linen, white\"\r\n",
		"a,\"b\nc\",d\n", "\"unterminated\n", "\xff\xfe\x00a\x00", ",,,\n,,\n", "",
		" \ufeff,x\n", // a byte-order mark after a space: header matching wasn't stable
	} {
		f.Add([]byte(s))
	}
	known := map[string]string{"handle": "handle", "title": "title", "variant price": "price"}
	f.Fuzz(func(t *testing.T, data []byte) {
		r, err := NewReader(bytes.NewReader(data))
		if err != nil {
			if !errors.Is(err, ErrEncoding) && !errors.Is(err, io.EOF) {
				return // a read error is a fine answer
			}
			return
		}
		header, err := r.Read()
		if err != nil {
			return
		}
		for _, h := range header {
			if n := NormHeader(h); NormHeader(n) != n {
				t.Fatalf("NormHeader not stable: %q -> %q -> %q", h, n, NormHeader(n))
			}
		}
		cols := Columns(header, known)
		for rows := 0; rows < 1000; rows++ {
			rec, err := r.Read()
			if err != nil {
				return
			}
			for _, i := range cols {
				_ = Cell(rec, i)
			}
		}
	})
}
