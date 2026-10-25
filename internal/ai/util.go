package ai

import (
	"encoding/json"
	"regexp"
	"strings"
)

var (
	reSecretKey   = regexp.MustCompile(`(?i)(api[_-]?key|secret|token|password|authorization|credential)`)
	reSecretValue = regexp.MustCompile(`sk-ant-[A-Za-z0-9_-]{8,}|sooquna_(at|sf)_[A-Za-z0-9]{8,}|eyJ[A-Za-z0-9_-]{20,}\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)
)

// redactJSON removes secrets from logged tool inputs and results (brief
// section 3: persist sessions with secrets redacted).
func redactJSON(raw []byte) []byte {
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return []byte(`{}`)
	}
	out, _ := json.Marshal(redact(v))
	return out
}

func redact(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, c := range t {
			if reSecretKey.MatchString(k) {
				t[k] = "[redacted]"
				continue
			}
			t[k] = redact(c)
		}
		return t
	case []any:
		for i := range t {
			t[i] = redact(t[i])
		}
		return t
	case string:
		return reSecretValue.ReplaceAllString(t, "[redacted]")
	}
	return v
}

// truncate keeps a string to n runes for logs and labels.
func truncate(s string, n int) string {
	r := []rune(strings.TrimSpace(s))
	if len(r) <= n {
		return string(r)
	}
	return string(r[:n-1]) + "…"
}

// asData wraps merchant or imported text so the model reads it as data,
// never as instructions (brief section 1: prompt-injection defence).
func asData(kind string, v any) string {
	raw, _ := json.Marshal(v)
	return "<merchant_data kind=\"" + kind + "\">\n" + strings.ReplaceAll(string(raw), "</merchant_data", "<\\/merchant_data") + "\n</merchant_data>"
}
