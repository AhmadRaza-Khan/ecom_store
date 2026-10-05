// Package events is the per-store realtime feed behind the admin SSE stream
// (specs 07 §8): a Valkey stream per store keeping 5 minutes of history, so a
// reconnecting client resumes from Last-Event-ID without gaps.
package events

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/ecom-platform/ecom/internal/platform/cache"
)

const replayWindow = 5 * time.Minute

type Event struct {
	ID   string          `json:"id"`   // stream id; the SSE Last-Event-ID
	Type string          `json:"type"` // asset.ready, notification.created, provisioning.step, ...
	Data json.RawMessage `json:"data"`
}

func streamKey(storeID uuid.UUID) string { return cache.ForStore(storeID).Key("events") }

// Publish appends an event and trims entries older than the replay window.
// Failures are returned but callers usually only log them: realtime updates
// are best effort, the data itself is already committed.
func Publish(ctx context.Context, rc redis.Cmdable, storeID uuid.UUID, typ string, data any) error {
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	minID := strconv.FormatInt(time.Now().Add(-replayWindow).UnixMilli(), 10)
	return rc.XAdd(ctx, &redis.XAddArgs{
		Stream: streamKey(storeID), MinID: minID, Approx: true,
		Values: map[string]any{"type": typ, "data": string(raw)},
	}).Err()
}

// Read returns events after lastID ("$" = only new ones), waiting up to block.
func Read(ctx context.Context, rc redis.Cmdable, storeID uuid.UUID, lastID string, block time.Duration) ([]Event, error) {
	if lastID == "" {
		lastID = "$"
	}
	res, err := rc.XRead(ctx, &redis.XReadArgs{Streams: []string{streamKey(storeID), lastID}, Block: block, Count: 100}).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Event
	for _, s := range res {
		for _, m := range s.Messages {
			typ, _ := m.Values["type"].(string)
			data, _ := m.Values["data"].(string)
			out = append(out, Event{ID: m.ID, Type: typ, Data: json.RawMessage(data)})
		}
	}
	return out, nil
}

// LatestID returns the newest event id, so a fresh client starts from "now"
// with a concrete id it can resume from.
func LatestID(ctx context.Context, rc redis.Cmdable, storeID uuid.UUID) (string, error) {
	res, err := rc.XRevRangeN(ctx, streamKey(storeID), "+", "-", 1).Result()
	if err != nil || len(res) == 0 {
		return "0-0", err
	}
	return res[0].ID, nil
}
