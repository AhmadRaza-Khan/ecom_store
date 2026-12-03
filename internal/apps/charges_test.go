package apps

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestDeveloperShare(t *testing.T) {
	// Under the threshold the developer keeps everything.
	assert.Equal(t, int64(10_000), developerShare(10_000, 0, 85))
	// Crossing it: the part over it is shared.
	assert.Equal(t, int64(1_000+850), developerShare(2_000, AppFeeFreeMinor-1_000, 85))
	// Past it.
	assert.Equal(t, int64(8_500), developerShare(10_000, AppFeeFreeMinor+5, 85))
	assert.Equal(t, int64(0), developerShare(10_000, AppFeeFreeMinor, 0))
}

func TestAppBillLine(t *testing.T) {
	start := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	end := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	at := func(d int) time.Time { return start.AddDate(0, 0, d) }
	ptr := func(t time.Time) *time.Time { return &t }

	// A whole month is the price.
	amount, from, to := appBillLine("recurring", 3000, "month", at(-40), nil, ptr(start), nil, start, end)
	assert.Equal(t, int64(3000), amount)
	assert.Equal(t, start, from)
	assert.Equal(t, end, to)

	// Approved on the 16th: half the month.
	amount, _, _ = appBillLine("recurring", 3000, "month", at(15), nil, nil, nil, start, end)
	assert.Equal(t, int64(1500), amount)

	// Trial until the 11th, uninstalled on the 21st: 10 days.
	amount, from, to = appBillLine("recurring", 3000, "month", at(0), ptr(at(10)), nil, ptr(at(20)), start, end)
	assert.Equal(t, int64(1000), amount)
	assert.Equal(t, at(10), from)
	assert.Equal(t, at(20), to)

	// Still in the trial at the month's end: nothing.
	amount, _, _ = appBillLine("recurring", 3000, "month", at(25), ptr(at(40)), nil, nil, start, end)
	assert.Equal(t, int64(0), amount)

	// Yearly plans by the day of the year.
	amount, _, _ = appBillLine("recurring", 36500, "year", at(-1), nil, ptr(start), nil, start, end)
	assert.Equal(t, int64(3000), amount)

	// One-time: the price.
	amount, _, _ = appBillLine("one_time", 500, "", at(3), nil, nil, nil, start, end)
	assert.Equal(t, int64(500), amount)
}
