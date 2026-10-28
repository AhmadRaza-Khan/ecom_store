package testutil

import (
	"testing"
	"time"
)

// fakeTB records how a quarantine ended.
type fakeTB struct {
	testing.TB
	skipped, failed bool
}

func (f *fakeTB) Helper()               {}
func (f *fakeTB) Skipf(string, ...any)  { f.skipped = true }
func (f *fakeTB) Fatalf(string, ...any) { f.failed = true }

func TestQuarantine(t *testing.T) {
	day := func(d int) string { return time.Now().AddDate(0, 0, d).Format(time.DateOnly) }
	for _, c := range []struct {
		name          string
		until         string
		skip, failure bool
	}{
		{"active", day(3), true, false},
		{"last day", day(0), true, false},
		{"expired", day(-1), false, true},
		{"too long", day(30), false, true},
		{"not a date", "next week", false, true},
	} {
		f := &fakeTB{}
		Quarantine(f, "owner", c.until, "#1")
		if f.skipped != c.skip || f.failed != c.failure {
			t.Errorf("%s: skipped=%v failed=%v", c.name, f.skipped, f.failed)
		}
	}
}
