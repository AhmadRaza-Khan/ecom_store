package ai

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
)

// A job's progress for the admin panel: steps ("Reading Home template"),
// streamed text, status and the result, in a Valkey stream per job so the
// panel can (re)connect from any API instance and pick up where it was.

const (
	jobStreamMax = 4000
	jobStreamTTL = 2 * time.Hour
	ticketTTL    = time.Minute
)

func jobStreamKey(store, job uuid.UUID) string {
	return cache.ForStore(store).Key("ai", "job", job.String())
}
func cancelKey(store, job uuid.UUID) string {
	return cache.ForStore(store).Key("ai", "cancel", job.String())
}
func ticketKey(t string) string { return cache.GlobalKey("ai_ticket", t) }

// JobEvent is one entry in a job's stream.
type JobEvent struct {
	ID   string          `json:"id"`
	Type string          `json:"type"` // step | text | thinking | status | changeset | question | done | error
	Data json.RawMessage `json:"data"`
}

func (s *Service) emit(ctx context.Context, job uuid.UUID, typ string, data any) {
	raw, _ := json.Marshal(data)
	key := jobStreamKey(current(ctx).ID, job)
	pipe := s.Cache.TxPipeline()
	pipe.XAdd(ctx, &redis.XAddArgs{Stream: key, MaxLen: jobStreamMax, Approx: true, Values: map[string]any{"t": typ, "d": raw}})
	pipe.Expire(ctx, key, jobStreamTTL)
	if _, err := pipe.Exec(ctx); err != nil {
		s.Log.WarnContext(ctx, "ai: emit", "error", err)
	}
}

// readEvents blocks up to block for events after last ("0" = from the start).
func (s *Service) readEvents(ctx context.Context, store, job uuid.UUID, last string, block time.Duration) ([]JobEvent, error) {
	res, err := s.Cache.XRead(ctx, &redis.XReadArgs{Streams: []string{jobStreamKey(store, job), last}, Count: 200, Block: block}).Result()
	if errors.Is(err, redis.Nil) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []JobEvent
	for _, st := range res {
		for _, m := range st.Messages {
			t, _ := m.Values["t"].(string)
			d, _ := m.Values["d"].(string)
			out = append(out, JobEvent{ID: m.ID, Type: t, Data: json.RawMessage(d)})
		}
	}
	return out, nil
}

// ---------- cancel (works across API instances) ----------

func (s *Service) requestCancel(ctx context.Context, job uuid.UUID) {
	if c, ok := s.running.Load(job); ok {
		c.(context.CancelFunc)()
	}
	_ = s.Cache.Set(ctx, cancelKey(current(ctx).ID, job), "1", jobStreamTTL).Err()
}

func (s *Service) cancelRequested(ctx context.Context, store, job uuid.UUID) bool {
	n, _ := s.Cache.Exists(ctx, cancelKey(store, job)).Result()
	return n > 0
}

// ---------- stream tickets (EventSource can't send a bearer token) ----------

type streamTicket struct {
	Store  uuid.UUID `json:"store_id"`
	Job    uuid.UUID `json:"job_id"`
	UserID string    `json:"user_id"`
}

func (s *Service) newTicket(ctx context.Context, job uuid.UUID, userID string) (string, error) {
	t := crypto.NewToken()
	raw, _ := json.Marshal(streamTicket{Store: current(ctx).ID, Job: job, UserID: userID})
	return t, s.Cache.Set(ctx, ticketKey(t), raw, ticketTTL).Err()
}

// redeem is single use.
func (s *Service) redeem(ctx context.Context, t string, store, job uuid.UUID) bool {
	raw, err := s.Cache.GetDel(ctx, ticketKey(t)).Bytes()
	if err != nil {
		return false
	}
	var tk streamTicket
	return json.Unmarshal(raw, &tk) == nil && tk.Store == store && tk.Job == job
}
