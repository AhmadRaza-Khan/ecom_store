package adminapi

import (
	"encoding/json"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/getkin/kin-openapi/openapi3"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Contract (specs 37 §1): every response the API sent for the docs'
// examples (recorded by TestAPIDocsExamples against a real store) is one the
// OpenAPI document promises: the operation exists, the status code is
// documented for it, and the body matches the documented schema (error
// bodies the Error schema).
func TestAPIResponsesMatchOpenAPI(t *testing.T) {
	doc, err := openapi3.NewLoader().LoadFromFile(openAPIFile)
	require.NoError(t, err)
	require.NoError(t, doc.Validate(t.Context()), "the OpenAPI document is valid")

	raw, err := os.ReadFile(responsesFile)
	require.NoError(t, err)
	var recorded map[string]struct {
		Status int `json:"status"`
		Body   any `json:"body"`
	}
	require.NoError(t, json.Unmarshal(raw, &recorded))
	require.NotEmpty(t, recorded)

	checked := 0
	for key, res := range recorded {
		if strings.Contains(key, "__") { // setup runs, not documented operations
			continue
		}
		method, path, ok := strings.Cut(key, " ")
		require.True(t, ok, key)
		item := doc.Paths.Value(path)
		if !assert.NotNil(t, item, "%s: no such path in the OpenAPI document", key) {
			continue
		}
		op := item.GetOperation(method)
		if !assert.NotNil(t, op, "%s: no such operation in the OpenAPI document", key) {
			continue
		}
		ref := op.Responses.Status(res.Status)
		if ref == nil {
			ref = op.Responses.Default()
		}
		if !assert.NotNil(t, ref, "%s answered %d, which the document doesn't list", key, res.Status) || ref.Value == nil {
			continue
		}
		mt := ref.Value.Content.Get("application/json")
		if res.Status == 204 || mt == nil || mt.Schema == nil || mt.Schema.Value == nil {
			checked++
			continue
		}
		assert.NoError(t, mt.Schema.Value.VisitJSON(res.Body, openapi3.MultiErrors()),
			"%s: the %s response doesn't match its schema", key, strconv.Itoa(res.Status))
		checked++
	}
	assert.Greater(t, checked, 150, "most operations have a recorded response")
}
