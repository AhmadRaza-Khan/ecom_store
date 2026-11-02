import { test } from "@playwright/test";

// quarantine skips a flaky test until a date, with an owner and the issue
// tracking the fix (specs 37 §2: quarantined within 24 hours, fixed within a
// week). Once the date has passed the test fails again. Call it first in the
// test body:
//
//   quarantine("ahmad", "2026-11-04", "#412 thank-you page races the order");
export function quarantine(owner: string, until: string, issue: string) {
  const day = new Date(`${until}T23:59:59Z`);
  if (Number.isNaN(day.getTime())) throw new Error(`quarantine: ${until} is not a date (YYYY-MM-DD)`);
  if (day.getTime() - Date.now() > 8 * 864e5) throw new Error(`quarantine: ${until} is more than a week away`);
  if (Date.now() > day.getTime()) throw new Error(`quarantine expired on ${until} (owner ${owner}): fix the test or delete it: ${issue}`);
  test.info().annotations.push({ type: "quarantine", description: `${owner} until ${until}: ${issue}` });
  test.skip(true, `quarantined until ${until} (owner ${owner}): ${issue}`);
}
