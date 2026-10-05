package events

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/ecom-platform/ecom/internal/testutil/valkeytest"
)

func TestPublishReadResume(t *testing.T) {
	ctx := context.Background()
	rc := valkeytest.New(t)
	store, other := uuid.New(), uuid.New()

	start, err := LatestID(ctx, rc, store)
	require.NoError(t, err)
	require.NoError(t, Publish(ctx, rc, store, "a", map[string]int{"n": 1}))
	require.NoError(t, Publish(ctx, rc, store, "b", map[string]int{"n": 2}))
	require.NoError(t, Publish(ctx, rc, other, "x", nil))

	evs, err := Read(ctx, rc, store, start, 10*time.Millisecond)
	require.NoError(t, err)
	require.Len(t, evs, 2, "only this store's events")
	assert.Equal(t, "a", evs[0].Type)
	assert.JSONEq(t, `{"n":1}`, string(evs[0].Data))

	// Resume after the first: only the second is replayed.
	evs, err = Read(ctx, rc, store, evs[0].ID, 10*time.Millisecond)
	require.NoError(t, err)
	require.Len(t, evs, 1)
	assert.Equal(t, "b", evs[0].Type)

	// Blocking read wakes on a new event.
	got := make(chan []Event, 1)
	last := evs[0].ID
	go func() {
		e, _ := Read(ctx, rc, store, last, 2*time.Second)
		got <- e
	}()
	time.Sleep(50 * time.Millisecond)
	require.NoError(t, Publish(ctx, rc, store, "c", nil))
	select {
	case e := <-got:
		require.Len(t, e, 1)
		assert.Equal(t, "c", e[0].Type)
	case <-time.After(3 * time.Second):
		t.Fatal("blocking read did not wake")
	}
}
