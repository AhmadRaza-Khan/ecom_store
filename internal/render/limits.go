package render

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"time"

	"github.com/google/uuid"
)

// Render limits (specs 17 §4): a theme can't take a store's (or anyone
// else's) storefront down with runaway loops or slow pages.
const (
	maxLoop      = 10_000  // iterations per loop
	maxLoopTotal = 100_000 // iterations per page
	renderBudget = 2 * time.Second
	perStoreJobs = 8 // concurrent renders per store and process
)

type iterable interface {
	Len() int
	Index(int) any
}

// loopGuard wraps a for/tablerow collection: it can't run longer than the
// limits allow (the loop is cut short, never an infinite spin).
type loopGuard struct {
	inner iterable
	n     int
	st    *state
}

func (g *loopGuard) Len() int { return g.n }
func (g *loopGuard) Index(i int) any {
	g.st.loops++
	return g.inner.Index(i)
}

type sliceIter struct{ v reflect.Value }

func (s sliceIter) Len() int        { return s.v.Len() }
func (s sliceIter) Index(i int) any { return s.v.Index(i).Interface() }

// guardLoop is the __loop filter the preprocessor puts on every loop.
func guardLoop(v any, st *state) any {
	if st == nil {
		return v
	}
	var it iterable
	switch t := unsafe(v).(type) {
	case nil:
		return v
	case iterable:
		it = t
	default:
		rv := reflect.ValueOf(t)
		if rv.Kind() != reflect.Slice && rv.Kind() != reflect.Array {
			return v // maps and strings iterate as the library does
		}
		it = sliceIter{rv}
	}
	n := it.Len()
	limit := min(maxLoop, maxLoopTotal-st.loops)
	if st.ctx.Err() != nil {
		limit = 0
	}
	if n > limit {
		n = max(limit, 0)
		if !st.loopsCut {
			st.loopsCut = true
			st.problem("loop", errors.New("a loop ran into the render limit (10,000 per loop, 100,000 per page) and was cut short"))
		}
	}
	return &loopGuard{inner: it, n: n, st: st}
}

// gates caps concurrent renders per store: one store's traffic spike (or a
// slow theme) waits its turn instead of starving everyone else.
type gates struct {
	mu sync.Mutex
	m  map[uuid.UUID]chan struct{}
}

var errBusy = errors.New("too many pages rendering for this store")

func (g *gates) acquire(ctx context.Context, store uuid.UUID) (func(), error) {
	g.mu.Lock()
	if g.m == nil {
		g.m = map[uuid.UUID]chan struct{}{}
	}
	ch, ok := g.m[store]
	if !ok {
		ch = make(chan struct{}, perStoreJobs)
		g.m[store] = ch
	}
	g.mu.Unlock()
	t := time.NewTimer(renderBudget)
	defer t.Stop()
	select {
	case ch <- struct{}{}:
		return func() { <-ch }, nil
	case <-t.C:
		return nil, errBusy
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
