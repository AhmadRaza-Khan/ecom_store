package adminapi

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gopkg.in/yaml.v3"

	"github.com/sooquna/sooquna/internal/apps"
)

var updateExamples = flag.Bool("update", false, "rewrite golden files")

// The Admin API reference's examples (api/examples, sooquna.com/docs/api,
// specs 33): every operation has one, and the ones marked run work against a
// real store. Their responses are recorded for the docs.
const (
	examplesFile  = "../../api/examples/admin-" + apps.CurrentVersion + ".yaml"
	responsesFile = "../../api/examples/testdata/admin-" + apps.CurrentVersion + ".responses.json"
	openAPIFile   = "../../api/public-admin-" + apps.CurrentVersion + ".json"
)

type apiExample struct {
	Key         string         `yaml:"-"`
	Summary     string         `yaml:"summary"`
	Description string         `yaml:"description"`
	Query       map[string]any `yaml:"query"`
	Body        any            `yaml:"body"`
	Params      map[string]any `yaml:"params"`
	Run         bool           `yaml:"run"`
	Save        any            `yaml:"save"`       // "name" or {name: "dotted.path"}
	Idempotent  bool           `yaml:"idempotent"` // send an Idempotency-Key header
	File        map[string]any `yaml:"file"`       // the body is a file (docs only)
	Download    string         `yaml:"download"`   // the response is a file (docs only)
}

// loadAPIExamples keeps the file's order (the run order).
func loadAPIExamples(t *testing.T) []apiExample {
	t.Helper()
	raw, err := os.ReadFile(examplesFile)
	require.NoError(t, err)
	var doc yaml.Node
	require.NoError(t, yaml.Unmarshal(raw, &doc))
	m := doc.Content[0]
	var out []apiExample
	for i := 0; i < len(m.Content); i += 2 {
		var ex apiExample
		require.NoError(t, m.Content[i+1].Decode(&ex), m.Content[i].Value)
		ex.Key = m.Content[i].Value
		out = append(out, ex)
	}
	return out
}

func openAPIOperations(t *testing.T) map[string]bool {
	t.Helper()
	raw, err := os.ReadFile(openAPIFile)
	require.NoError(t, err)
	var doc struct {
		Paths map[string]map[string]any `json:"paths"`
	}
	require.NoError(t, json.Unmarshal(raw, &doc))
	ops := map[string]bool{}
	for p, item := range doc.Paths {
		for m := range item {
			ops[strings.ToUpper(m)+" "+p] = true
		}
	}
	return ops
}

func TestAPIDocsExamplesCover(t *testing.T) {
	ops := openAPIOperations(t)
	seen := map[string]bool{}
	for _, ex := range loadAPIExamples(t) {
		if strings.Contains(ex.Key, "__") { // an extra run (setup), not documented
			continue
		}
		assert.True(t, ops[ex.Key], "%s isn't in %s", ex.Key, openAPIFile)
		assert.False(t, seen[ex.Key], "%s listed twice", ex.Key)
		assert.NotEmpty(t, ex.Summary, ex.Key)
		seen[ex.Key] = true
		for _, name := range regexp.MustCompile(`\{(\w+)\}`).FindAllStringSubmatch(ex.Key, -1) {
			if ex.Run {
				assert.Contains(t, ex.Params, name[1], "%s runs, so it needs params.%s", ex.Key, name[1])
			}
		}
	}
	for op := range ops {
		assert.True(t, seen[op], "%s has no example in %s", op, examplesFile)
	}
}

var refRe = regexp.MustCompile(`^\$([a-z_]+)((?:\.[a-z_0-9]+)*)$`)

func lookup(v any, path string) any {
	for _, k := range strings.Split(strings.Trim(path, "."), ".") {
		if k == "" {
			continue
		}
		switch t := v.(type) {
		case map[string]any:
			v = t[k]
		case []any:
			i, err := strconv.Atoi(k)
			if err != nil || i >= len(t) {
				return nil
			}
			v = t[i]
		default:
			return nil
		}
	}
	return v
}

func TestAPIDocsExamples(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	var scopes []string
	for _, sc := range apps.ScopeCatalog() {
		switch {
		case sc.Special:
			scopes = append(scopes, sc.Key)
		case sc.ReadOnly:
			scopes = append(scopes, "read_"+sc.Key)
		default:
			scopes = append(scopes, "write_"+sc.Key) // write_ includes read_
		}
	}
	status, app := e.do(stepped(e.ownerID), http.MethodPost, e.store("/apps"), map[string]any{"name": "Docs", "developer_email": "docs@sooquna.test", "scopes": scopes})
	require.Equal(t, http.StatusCreated, status, "%v", app)
	token := app["tokens"].([]any)[0].(map[string]any)["value"].(string)
	e.setFeature("gift_cards", ptrBool(true), nil) // on the plans that have it

	saved := map[string]any{}
	var resolve func(v any) any
	resolve = func(v any) any {
		switch x := v.(type) {
		case string:
			if m := refRe.FindStringSubmatch(x); m != nil {
				r := lookup(saved[m[1]], m[2])
				assert.NotNil(t, r, "unresolved %s", x)
				return r
			}
			return x
		case map[string]any:
			out := map[string]any{}
			for k, y := range x {
				out[k] = resolve(y)
			}
			return out
		case []any:
			out := make([]any, len(x))
			for i, y := range x {
				out[i] = resolve(y)
			}
			return out
		}
		return v
	}

	responses := map[string]any{}
	for _, ex := range loadAPIExamples(t) {
		if !ex.Run {
			continue
		}
		key, _, extra := strings.Cut(ex.Key, "__") // "POST /locations__warehouse": another run of the operation
		method, path, _ := strings.Cut(key, " ")
		for k, v := range ex.Params {
			path = strings.ReplaceAll(path, "{"+k+"}", fmt.Sprint(resolve(v)))
		}
		if len(ex.Query) > 0 {
			q := url.Values{}
			for k, v := range ex.Query {
				q.Set(k, fmt.Sprint(resolve(v)))
			}
			path += "?" + q.Encode()
		}
		var body any
		if ex.Body != nil {
			body = resolve(ex.Body)
		}
		var extraHdr map[string]string
		if ex.Idempotent {
			extraHdr = map[string]string{"Idempotency-Key": uuid.NewString()}
		}
		status, out, hdr := e.apiWith(token, method, v1+path, body, extraHdr)
		for status == http.StatusTooManyRequests { // the app's bucket: wait as a client would
			wait, _ := strconv.Atoi(hdr.Get("Retry-After"))
			time.Sleep(time.Duration(max(wait, 1)) * time.Second)
			status, out, hdr = e.apiWith(token, method, v1+path, body, extraHdr)
		}
		if !assert.True(t, status >= 200 && status < 300, "%s → %d %v", ex.Key, status, out) {
			continue
		}
		if !extra {
			responses[ex.Key] = map[string]any{"status": status, "body": out}
		}
		switch s := ex.Save.(type) {
		case string:
			saved[s] = out
		case map[string]any:
			for name, p := range s {
				saved[name] = lookup(out, fmt.Sprint(p))
			}
		}
	}

	got := normalizeResponses(responses)
	if *updateExamples {
		b, err := json.MarshalIndent(got, "", "  ")
		require.NoError(t, err)
		require.NoError(t, os.MkdirAll("../../api/examples/testdata", 0o755))
		require.NoError(t, os.WriteFile(responsesFile, append(b, '\n'), 0o644))
		return
	}
	b, err := os.ReadFile(responsesFile)
	require.NoError(t, err, "run with -update to record the responses")
	var want map[string]any
	require.NoError(t, json.Unmarshal(b, &want))
	// Responses carry fields that change with the code; the docs only need
	// every example that runs to have one.
	var missing []string
	for k := range got {
		if want[k] == nil {
			missing = append(missing, k)
		}
	}
	sort.Strings(missing)
	assert.Empty(t, missing, "recorded responses are missing; run with -update")
}

var (
	uuidRe = regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b`)
	timeRe = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d+)?(Z|[+-]\d{2}:\d{2})`)
	secret = regexp.MustCompile(`(sooquna_(at|sf)_|whsec_)[A-Za-z0-9]+`)
)

// normalizeResponses makes recorded responses stable and readable: IDs
// become sample IDs (the same ID, the same sample), times one date, long
// lists their first two items.
func normalizeResponses(in map[string]any) map[string]any {
	ids := map[string]string{}
	var walk func(v any) any
	walk = func(v any) any {
		switch t := v.(type) {
		case string:
			t = uuidRe.ReplaceAllStringFunc(t, func(u string) string {
				if s, ok := ids[u]; ok {
					return s
				}
				s := fmt.Sprintf("0193a1b2-c3d4-7e5f-8a6b-%012d", len(ids)+1)
				ids[u] = s
				return s
			})
			t = timeRe.ReplaceAllString(t, "2026-10-18T09:30:00Z")
			t = secret.ReplaceAllString(t, "${1}…")
			if len(t) > 300 {
				t = t[:300] + "…"
			}
			return t
		case map[string]any:
			out := map[string]any{}
			keys := make([]string, 0, len(t))
			for k := range t {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				out[k] = walk(t[k])
			}
			return out
		case []any:
			n := min(len(t), 2)
			out := make([]any, n)
			for i := range n {
				out[i] = walk(t[i])
			}
			return out
		}
		return v
	}
	keys := make([]string, 0, len(in))
	for k := range in {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := map[string]any{}
	for _, k := range keys {
		out[k] = walk(in[k])
	}
	return out
}

// apiWith is api with extra request headers.
func (e *env) apiWith(token, method, path string, body any, hdr map[string]string) (int, map[string]any, http.Header) {
	e.t.Helper()
	var rd io.Reader
	if body != nil {
		raw, _ := json.Marshal(body)
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequestWithContext(e.t.Context(), method, path, rd)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Sooquna-Access-Token", token)
	for k, v := range hdr {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	e.router.ServeHTTP(rec, req)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out, rec.Header()
}
