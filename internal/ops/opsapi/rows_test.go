package opsapi

import (
	"encoding/json"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJSONValueUUIDs(t *testing.T) {
	id := uuid.MustParse("0b8f1c3e-2d4a-4f6b-9c1e-7a5d3b2f1e0c")
	m := map[string]any{"id": [16]byte(id), "ids": []any{[16]byte(id), nil}, "name": "Agency", "n": int64(3), "none": nil}
	for k, v := range m {
		m[k] = jsonValue(v)
	}
	b, err := json.Marshal(m)
	require.NoError(t, err)
	assert.JSONEq(t, `{"id":"`+id.String()+`","ids":["`+id.String()+`",null],"name":"Agency","n":3,"none":null}`, string(b))
}
