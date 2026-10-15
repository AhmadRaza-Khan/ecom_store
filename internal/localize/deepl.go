package localize

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// DeepL is the machine-translation provider (DEEPL_API_KEY). Free-plan keys
// end in ":fx" and use the free API host.
type DeepL struct {
	Key  string
	HTTP *http.Client
}

func NewDeepL(key string) *DeepL {
	if key == "" {
		return nil
	}
	return &DeepL{Key: key, HTTP: &http.Client{Timeout: 30 * time.Second}}
}

func (d *DeepL) Translate(ctx context.Context, from, to string, texts []string, html bool) ([]string, error) {
	host := "https://api.deepl.com"
	if strings.HasSuffix(d.Key, ":fx") {
		host = "https://api-free.deepl.com"
	}
	body := map[string]any{"text": texts, "source_lang": strings.ToUpper(from), "target_lang": strings.ToUpper(to)}
	if html {
		body["tag_handling"] = "html"
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, host+"/v2/translate", bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "DeepL-Auth-Key "+d.Key)
	req.Header.Set("Content-Type", "application/json")
	res, err := d.HTTP.Do(req) //nolint:gosec // fixed DeepL host
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("deepl: HTTP %d", res.StatusCode)
	}
	var out struct {
		Translations []struct {
			Text string `json:"text"`
		} `json:"translations"`
	}
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		return nil, err
	}
	list := make([]string, len(out.Translations))
	for i, t := range out.Translations {
		list[i] = t.Text
	}
	return list, nil
}
