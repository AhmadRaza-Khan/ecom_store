// Package mediaurl builds and checks image transform URLs (specs 24 §3). It
// has no cgo dependencies; the transforms themselves are in mediaproc.
package mediaurl

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

// Transform parameters (specs 24 §3): width, optional height and crop, bucketed
// to 10px steps up to 4096 so the cache can't be busted with arbitrary sizes.
// Off-grid sizes must carry an HMAC signature issued by our own templates.
type Transform struct {
	Width  int
	Height int
	Crop   string // "" (fit), "c" (centre), "a" (attention / smart)
	Format string // webp | avif | jpg
	Sig    string
}

const maxTransformDim = 4096

var errBadTransform = errors.New("media: invalid transform")

// String is the canonical params segment (without signature).
func (t Transform) String() string {
	s := "w" + strconv.Itoa(t.Width)
	if t.Height > 0 {
		s += "-h" + strconv.Itoa(t.Height)
	}
	if t.Crop != "" {
		s += "-c" + t.Crop
	}
	return s
}

// ParseTransform parses "w600-h600-cc-s<sig>" and the extension.
func ParseTransform(params, format string) (Transform, error) {
	t := Transform{Format: format}
	if format != "webp" && format != "avif" && format != "jpg" {
		return t, errBadTransform
	}
	for _, part := range strings.Split(params, "-") {
		if len(part) < 2 {
			return t, errBadTransform
		}
		val := part[1:]
		switch part[0] {
		case 'w', 'h':
			n, err := strconv.Atoi(val)
			if err != nil || n < 1 || n > maxTransformDim {
				return t, errBadTransform
			}
			if part[0] == 'w' {
				t.Width = n
			} else {
				t.Height = n
			}
		case 'c':
			if val != "c" && val != "a" {
				return t, errBadTransform
			}
			t.Crop = val
		case 's':
			t.Sig = val
		default:
			return t, errBadTransform
		}
	}
	if t.Width == 0 || (t.Crop != "" && t.Height == 0) {
		return t, errBadTransform
	}
	return t, nil
}

func (t Transform) onGrid() bool { return t.Width%10 == 0 && t.Height%10 == 0 }

// Signer issues and checks transform signatures.
type Signer struct{ Key []byte }

func (s Signer) sign(storeID, assetID uuid.UUID, t Transform) string {
	m := hmac.New(sha256.New, s.Key)
	fmt.Fprintf(m, "%s/%s/%s.%s", storeID, assetID, t.String(), t.Format)
	return hex.EncodeToString(m.Sum(nil))[:16]
}

// URL builds a transform URL on the media host, signing off-grid sizes.
func (s Signer) URL(baseURL string, storeID, assetID uuid.UUID, t Transform) string {
	params := t.String()
	if !t.onGrid() {
		params += "-s" + s.sign(storeID, assetID, t)
	}
	return fmt.Sprintf("%s/t/%s/%s/%s.%s", strings.TrimRight(baseURL, "/"), storeID, assetID, params, t.Format)
}

// Valid reports whether t may be served: on-grid, or signed by us.
func (s Signer) Valid(storeID, assetID uuid.UUID, t Transform) bool {
	if t.onGrid() {
		return true
	}
	return t.Sig != "" && hmac.Equal([]byte(t.Sig), []byte(s.sign(storeID, assetID, t)))
}
