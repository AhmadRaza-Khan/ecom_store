package functions

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/functions/fntest"
)

func TestRuntime(t *testing.T) {
	ctx := context.Background()
	r := NewRuntime(ctx)
	t.Cleanup(func() { _ = r.Close(ctx) })

	res, err := r.RunWASM(ctx, fntest.Const(`{"ok":true}`), []byte(`{}`))
	require.NoError(t, err)
	assert.JSONEq(t, `{"ok":true}`, string(res.Output))

	// An infinite loop is cut off at the deadline; the caller goes on.
	start := time.Now()
	_, err = r.RunWASM(ctx, fntest.Loop(), []byte(`{}`))
	assert.ErrorIs(t, err, ErrTimeout)
	assert.Less(t, time.Since(start), 2*time.Second)

	_, err = r.RunWASM(ctx, fntest.Trap(), []byte(`{}`))
	assert.Error(t, err)
	_, err = r.RunWASM(ctx, fntest.Const(""), []byte(`{}`))
	assert.ErrorIs(t, err, ErrNoAnswer)
	_, err = r.RunWASM(ctx, []byte("not wasm"), nil)
	assert.Error(t, err)
	_, err = r.RunWASM(ctx, fntest.Const("{}"), make([]byte, MaxInputBytes+1))
	assert.ErrorIs(t, err, ErrTooLarge)
}
