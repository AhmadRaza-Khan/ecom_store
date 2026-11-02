package testutil

import (
	"testing"
	"time"
)

// Quarantine skips a flaky test until a date, with an owner and the issue
// tracking the fix (specs 37 §2: quarantined within 24 hours, fixed within a
// week). After the date the test fails again, so a quarantine can't be
// forgotten:
//
//	testutil.Quarantine(t, "ahmad", "2026-11-04", "#412 order numbers race under -race")
func Quarantine(t testing.TB, owner, until, issue string) {
	t.Helper()
	day, err := time.Parse(time.DateOnly, until)
	if err != nil {
		t.Fatalf("quarantine: until %q is not a date (YYYY-MM-DD)", until)
		return
	}
	if day.Sub(time.Now()) > 8*24*time.Hour {
		t.Fatalf("quarantine: %s is more than a week away; flaky tests are fixed within a week", until)
		return
	}
	if time.Now().Before(day.Add(24 * time.Hour)) {
		t.Skipf("quarantined until %s (owner %s): %s", until, owner, issue)
		return
	}
	t.Fatalf("quarantine expired on %s (owner %s): fix the test or delete it: %s", until, owner, issue)
}
