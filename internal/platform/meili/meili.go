// Package meili is a small Meilisearch client (specs 25): the handful of
// REST calls the search module needs, plus tenant tokens. A dependency-free
// client keeps the surface we rely on explicit.
package meili

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type Client struct {
	base string
	key  string
	http *http.Client
}

// New returns a client for the instance at baseURL ("" = search disabled:
// callers fall back to the database).
func New(baseURL, masterKey string) *Client {
	if baseURL == "" {
		return nil
	}
	return &Client{base: strings.TrimRight(baseURL, "/"), key: masterKey, http: &http.Client{Timeout: 10 * time.Second}}
}

// Error is a Meilisearch API error.
type Error struct {
	Status  int
	Code    string `json:"code"`
	Message string `json:"message"`
}

func (e *Error) Error() string {
	return fmt.Sprintf("meilisearch %d %s: %s", e.Status, e.Code, e.Message)
}

func IsNotFound(err error) bool {
	var e *Error
	return errors.As(err, &e) && e.Status == http.StatusNotFound
}

func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, rd)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	res, err := c.http.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32<<20))
	if err != nil {
		return err
	}
	if res.StatusCode >= 300 {
		e := &Error{Status: res.StatusCode}
		_ = json.Unmarshal(raw, e)
		return e
	}
	if out != nil && len(raw) > 0 {
		return json.Unmarshal(raw, out)
	}
	return nil
}

// Task is an asynchronous operation (indexing, settings).
type Task struct {
	TaskUID int64  `json:"taskUid"`
	UID     int64  `json:"uid"`
	Status  string `json:"status"` // enqueued | processing | succeeded | failed | canceled
	Error   *struct {
		Message string `json:"message"`
		Code    string `json:"code"`
	} `json:"error"`
}

func (t Task) ID() int64 {
	if t.TaskUID != 0 {
		return t.TaskUID
	}
	return t.UID
}

// Wait polls a task until it finishes.
func (c *Client) Wait(ctx context.Context, t Task, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	delay := 20 * time.Millisecond
	for {
		var cur Task
		if err := c.do(ctx, http.MethodGet, fmt.Sprintf("/tasks/%d", t.ID()), nil, &cur); err != nil {
			return err
		}
		switch cur.Status {
		case "succeeded":
			return nil
		case "failed", "canceled":
			if cur.Error != nil {
				return fmt.Errorf("meilisearch task %d %s: %s", t.ID(), cur.Error.Code, cur.Error.Message)
			}
			return fmt.Errorf("meilisearch task %d %s", t.ID(), cur.Status)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
		delay = min(delay*2, 500*time.Millisecond)
	}
}

func (c *Client) Health(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, "/health", nil, nil)
}

// Settings is the subset of index settings we manage.
type Settings struct {
	SearchableAttributes []string            `json:"searchableAttributes,omitempty"`
	FilterableAttributes []string            `json:"filterableAttributes,omitempty"`
	SortableAttributes   []string            `json:"sortableAttributes,omitempty"`
	RankingRules         []string            `json:"rankingRules,omitempty"`
	DisplayedAttributes  []string            `json:"displayedAttributes,omitempty"`
	Synonyms             map[string][]string `json:"synonyms,omitempty"`
	Pagination           *struct {
		MaxTotalHits int `json:"maxTotalHits"`
	} `json:"pagination,omitempty"`
	Faceting *struct {
		MaxValuesPerFacet int `json:"maxValuesPerFacet"`
	} `json:"faceting,omitempty"`
	// Embedders turn documents into vectors for hybrid (meaning) search.
	Embedders map[string]Embedder `json:"embedders,omitempty"`
}

// Embedder is a Meilisearch embedder (huggingFace runs inside Meilisearch;
// rest calls an embedding API).
type Embedder struct {
	Source           string         `json:"source"`
	Model            string         `json:"model,omitempty"`
	URL              string         `json:"url,omitempty"`
	APIKey           string         `json:"apiKey,omitempty"`
	Dimensions       int            `json:"dimensions,omitempty"`
	DocumentTemplate string         `json:"documentTemplate,omitempty"`
	Request          map[string]any `json:"request,omitempty"`
	Response         map[string]any `json:"response,omitempty"`
}

// Hybrid mixes keyword and meaning search (0 = keywords only, 1 = meaning only).
type Hybrid struct {
	SemanticRatio float64 `json:"semanticRatio"`
	Embedder      string  `json:"embedder"`
}

// EnsureIndex creates the index if needed and applies settings (waits).
func (c *Client) EnsureIndex(ctx context.Context, uid, primaryKey string, s Settings) error {
	var t Task
	err := c.do(ctx, http.MethodGet, "/indexes/"+uid, nil, nil)
	if IsNotFound(err) {
		if err := c.do(ctx, http.MethodPost, "/indexes", map[string]string{"uid": uid, "primaryKey": primaryKey}, &t); err != nil {
			return err
		}
		if err := c.Wait(ctx, t, time.Minute); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}
	if err := c.do(ctx, http.MethodPatch, "/indexes/"+uid+"/settings", s, &t); err != nil {
		return err
	}
	return c.Wait(ctx, t, 2*time.Minute)
}

func (c *Client) DeleteIndex(ctx context.Context, uid string) (Task, error) {
	var t Task
	err := c.do(ctx, http.MethodDelete, "/indexes/"+uid, nil, &t)
	return t, err
}

// AddDocuments upserts documents (replace by primary key).
func (c *Client) AddDocuments(ctx context.Context, uid string, docs any) (Task, error) {
	var t Task
	err := c.do(ctx, http.MethodPost, "/indexes/"+uid+"/documents", docs, &t)
	return t, err
}

func (c *Client) DeleteDocuments(ctx context.Context, uid string, ids []string) (Task, error) {
	var t Task
	err := c.do(ctx, http.MethodPost, "/indexes/"+uid+"/documents/delete-batch", ids, &t)
	return t, err
}

// DeleteByFilter removes every document matching filter ("store_id = x").
func (c *Client) DeleteByFilter(ctx context.Context, uid, filter string) (Task, error) {
	var t Task
	err := c.do(ctx, http.MethodPost, "/indexes/"+uid+"/documents/delete", map[string]string{"filter": filter}, &t)
	return t, err
}

// GetDocuments reads documents by filter (drift checks).
func (c *Client) GetDocuments(ctx context.Context, uid, filter string, fields []string, limit int, out any) error {
	body := map[string]any{"filter": filter, "limit": limit, "fields": fields}
	var res struct {
		Results json.RawMessage `json:"results"`
	}
	if err := c.do(ctx, http.MethodPost, "/indexes/"+uid+"/documents/fetch", body, &res); err != nil {
		return err
	}
	return json.Unmarshal(res.Results, out)
}

type SearchRequest struct {
	IndexUID             string   `json:"indexUid,omitempty"`
	Q                    string   `json:"q"`
	Filter               any      `json:"filter,omitempty"`
	Sort                 []string `json:"sort,omitempty"`
	Facets               []string `json:"facets,omitempty"`
	Offset               int      `json:"offset,omitempty"`
	Limit                int      `json:"limit"`
	AttributesToRetrieve []string `json:"attributesToRetrieve,omitempty"`
	MatchingStrategy     string   `json:"matchingStrategy,omitempty"`
	AttributesToSearchOn []string `json:"attributesToSearchOn,omitempty"`
	Hybrid               *Hybrid  `json:"hybrid,omitempty"`
	Distinct             string   `json:"distinct,omitempty"` // one hit per value of this attribute
}

type SearchResponse struct {
	Hits               []json.RawMessage         `json:"hits"`
	EstimatedTotalHits int                       `json:"estimatedTotalHits"`
	FacetDistribution  map[string]map[string]int `json:"facetDistribution"`
	FacetStats         map[string]struct {
		Min float64 `json:"min"`
		Max float64 `json:"max"`
	} `json:"facetStats"`
	ProcessingTimeMs int `json:"processingTimeMs"`
}

func (c *Client) Search(ctx context.Context, uid string, r SearchRequest) (SearchResponse, error) {
	r.IndexUID = ""
	var out SearchResponse
	err := c.do(ctx, http.MethodPost, "/indexes/"+uid+"/search", r, &out)
	return out, err
}

// MultiSearch runs several queries in one request (federated admin search).
func (c *Client) MultiSearch(ctx context.Context, rs []SearchRequest) ([]SearchResponse, error) {
	var out struct {
		Results []SearchResponse `json:"results"`
	}
	err := c.do(ctx, http.MethodPost, "/multi-search", map[string]any{"queries": rs}, &out)
	return out.Results, err
}

// ---------- tenant tokens ----------

type Key struct {
	UID     string   `json:"uid"`
	Key     string   `json:"key"`
	Name    string   `json:"name"`
	Actions []string `json:"actions"`
	Indexes []string `json:"indexes"`
}

// SearchKey returns (creating once) the API key tenant tokens are signed
// with: search-only, limited to the given indexes.
func (c *Client) SearchKey(ctx context.Context, name string, indexes []string) (Key, error) {
	var list struct {
		Results []Key `json:"results"`
	}
	if err := c.do(ctx, http.MethodGet, "/keys?limit=100", nil, &list); err != nil {
		return Key{}, err
	}
	for _, k := range list.Results {
		if k.Name == name {
			return k, nil
		}
	}
	var k Key
	err := c.do(ctx, http.MethodPost, "/keys", map[string]any{"name": name, "description": "Tenant tokens (scoped per store)",
		"actions": []string{"search"}, "indexes": indexes, "expiresAt": nil}, &k)
	return k, err
}

// TenantToken signs a JWT that limits searches to rules (index -> filter),
// e.g. {"adm_products": {"filter": "store_id = X"}}. Meilisearch enforces
// the filters on top of whatever the client sends.
func TenantToken(k Key, rules map[string]any, ttl time.Duration) (string, error) {
	enc := base64.RawURLEncoding
	header, _ := json.Marshal(map[string]string{"alg": "HS256", "typ": "JWT"})
	claims, err := json.Marshal(map[string]any{"searchRules": rules, "apiKeyUid": k.UID, "exp": time.Now().Add(ttl).Unix()})
	if err != nil {
		return "", err
	}
	signing := enc.EncodeToString(header) + "." + enc.EncodeToString(claims)
	mac := hmac.New(sha256.New, []byte(k.Key))
	mac.Write([]byte(signing))
	return signing + "." + enc.EncodeToString(mac.Sum(nil)), nil
}

// SearchWithToken runs a search the way a browser holding a tenant token
// would (tests, and a server-side check of the token).
func (c *Client) SearchWithToken(ctx context.Context, token, uid string, r SearchRequest) (SearchResponse, error) {
	tc := &Client{base: c.base, key: token, http: c.http}
	return tc.Search(ctx, uid, r)
}

// Quote makes a value safe inside a filter expression.
func Quote(v string) string {
	return `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(v) + `"`
}

// Escape is url.PathEscape for index uids built from input.
func Escape(s string) string { return url.PathEscape(s) }

// WaitIdle waits until no task is queued or running (tests, reindex tools).
func (c *Client) WaitIdle(ctx context.Context, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	for {
		var res struct {
			Total int `json:"total"`
		}
		if err := c.do(ctx, http.MethodGet, "/tasks?statuses=enqueued,processing&limit=1", nil, &res); err != nil {
			return err
		}
		if res.Total == 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(25 * time.Millisecond):
		}
	}
}

// UpdateSettings applies settings without waiting (an embedder change
// re-embeds every document in the background).
func (c *Client) UpdateSettings(ctx context.Context, uid string, s Settings) (Task, error) {
	var t Task
	err := c.do(ctx, http.MethodPatch, "/indexes/"+uid+"/settings", s, &t)
	return t, err
}
