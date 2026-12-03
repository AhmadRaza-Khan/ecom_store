package storefront

import (
	"encoding/base64"
	"time"
)

func base64Encode(b []byte) string { return base64.RawURLEncoding.EncodeToString(b) }

func base64Decode(s string) ([]byte, error) { return base64.RawURLEncoding.DecodeString(s) }

func parseTime(s string) (time.Time, error) { return time.Parse(time.RFC3339, s) }
