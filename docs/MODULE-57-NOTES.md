# V2 module 57: scheduled publishing and the launchpad (build notes)

Spec: `specs-v2/57_scheduled_publishing_launchpad.txt`.

## Where things are

- **Migration** `202611290084_launchpad.sql`:
  - `launch_events`: status `draft | scheduled | running | live | reverting | completed | failed | cancelled`, plus
    `failed_phase` and the last `preflight`.
  - `launch_event_actions`: ordered, with `params`, a `snapshot`, and a start and end status per step.
  - `theme_publish_schedules`.
  - `unpublish_at` on products, pages and articles.
  - RLS on the new tables. `launchpad.manage` goes to roles that can publish themes.
- **Permission** `launchpad.manage` (online store group). It's also the API scope `launchpad`; scheduled theme
  publishes use the `themes` scope.
- **Service** `internal/launchpad`:
  - `actions.go`: the change kinds. Each is validated when saved, applied with a snapshot of what it replaced, and
    reverted from that snapshot.
    - `theme_publish`, using `theme.PublishIn`.
    - `theme_file`: a JSON template, section group or settings_data, via `theme.WriteFileIn`. The live theme still
      refuses files with errors.
    - `products_publish` and `collections_publish`, via `catalog.SetOnlineIn` and `OnlineIn`.
    - `prices`: explicit prices per variant, or a percentage off a collection or chosen products, with compare-at
      `original | keep | clear`. All prices are written by one `UPDATE … FROM unnest(…)`. Then one `product.updated`
      per product, so search, feeds and smart collections follow through the outbox.
    - `discounts`: active = `starts_at ≤ now`, no end; inactive = ends now. The original dates are snapshotted.
    - `menu`: its items are replaced. They're validated with `content.ValidateMenuItems`.
    - `password`: `store_settings.password_protected`. Closing the store needs a storefront password.
  - `run.go`:
    - The start (or end) is claimed (`running` or `reverting`), then runs in **one transaction**, each step in a
      savepoint. A failed step rolls everything back.
    - The event is then `failed` with that step marked. An in-app notification (critical, to `launchpad.manage`)
      says nothing was changed, or, for an end, that the changes are still live.
    - Retry runs the failed phase again. Skip marks a step `skipped`.
    - After a commit: the store's page-cache epoch is bumped and the warm-up runs.
    - The sweep (`launchpad.sweep`, every 15 s) runs due ends first, then starts, then theme schedules. It also
      marks runs cut off more than 10 minutes ago as failed.
  - `preflight.go`, the check:
    - a **dry run**: every pending change applied in a savepoint, then rolled back;
    - conflicts: another scheduled or live event in an overlapping window touching the same theme, theme file,
      variant price, product or collection visibility, discount, menu or password page;
    - an out-of-stock warning;
    - notes for "the store closes" and "no end".

    Errors block scheduling. The result is kept on the event even when scheduling is refused.
  - `preview.go`: a preview link (`?preview_launch=`, 1 hour, in Redis like theme previews). The renderer
    (`render/launch.go`):
    - applies the event's pending changes in a savepoint of its own render transaction, renders, and rolls back in
      `state.close` before the commit;
    - skips the shared compiled-theme cache for those renders;
    - is never page-cached;
    - shows the bar "Previewing launch …".
  - `warm.go`: after a start or end, home, the 40 largest collections and the best sellers of the last 30 days
    (200 pages in all) are fetched in the background from the store's public URL. `LAUNCH_WARMUP` turns it on
    (default true; struct-built configs, as in tests, leave it off).
  - `themes.go`: scheduled theme publishes. They publish at `publish_at` and record the previous theme, which comes
    back at `revert_at`. Cancelling one already live cancels only the switch back. One open schedule per theme. A
    failure is recorded and notified.
  - `handler.go`: `/launch-events` (CRUD, `/check`, `/schedule`, `/unschedule`, `/start`, `/end`, `/retry`,
    `/actions/{id}/skip`, `/preview`) and `/theme-schedules`.
- **Scheduled hiding**:
  - Products take `unpublish_at` (`catalog.OptionalTime`: left out keeps it, null clears it). The catalog's
    every-minute publish job also hides due products.
  - Pages and articles take `unpublish_at`, and the content publish job hides them.
- **Webhooks** `launchpad/started` and `launchpad/ended`, with the event as payload. The routes are in the public
  API (previews excluded), with examples.
- **Ops (31)**: `GET /metrics` has `upcoming_launches`, covering scheduled and live events in the next 14 days with
  change and price counts.
- **Admin**:
  - **Growth › Launchpad**: a list, plus an editor with change builders per kind, reorder, per-step status, the
    check results, and Check / Schedule / Back to draft / Preview / Start now / End now / Retry / Skip.
  - **Themes**: "Schedule publish" in the theme menu, and a "Scheduled" card.
  - "Hide from the storefront on" on products, and "Set a date to hide it" on pages and blog posts.
  - The event JSON carries `refs` (names of the ids it points at) for display.
- **Help**: `help/marketing/launchpad.mdx` (English and Arabic), in the help nav, mapped to `/launchpad`.
- **Tests**:
  - `TestLaunchEvent`:
    - validation, a dry-run check that changes nothing, and scheduling;
    - an overlapping event refused, with its reason kept;
    - a preview showing the sale price only to the previewer;
    - the start: theme, 30% off with compare-at, product hidden, discount on, menu swapped;
    - the end: everything exactly restored;
    - a failing step rolling back the whole start, an alert, then skip + retry.
  - `TestScheduledThemePublish`: publish and switch back.
  - `TestLaunchEventAtScale`: **5,000 price changes plus a theme switch live in about 0.4 s**, and every price
    restored at the end.

## Decisions

1. **One transaction per phase, not step by step.** The spec asks for ordered, idempotent steps with progress,
   failure alerts and retry or skip, and also for consistency: no new theme with old prices. A single transaction
   gives both: each step has its own savepoint and status, and a failure undoes everything and names the step.
   Progress is visible per step after the run. A 5,000-price start takes well under a second, so there's nothing
   to watch in between.
2. **Starts are found by a 15-second sweep**, not a job per event. It survives restarts and edits to the start
   time, and meets "live within 60 s".
3. **Prices aren't staged in a separate price list.** The new prices are computed in memory from the snapshot and
   written in one statement at the start, which is atomic and fast. Search reindexing follows through the outbox
   within seconds, rather than through a parallel index swapped at the start: at our scale the swap adds
   machinery without visible benefit.
4. **The warm-up runs after the start**, not in the pre-flight. Pages cached before the start would show the old
   prices.
5. **Exact revert.** The end restores the snapshots, as the spec asks, so manual edits to the same prices, menu or
   discount during the event are undone. The help article warns about this.
6. **Discounts have no status column.** Turning one on means `starts_at ≤ now` with no end; turning it off means it
   ends now; the end restores its own dates.
7. **Conflicts are errors**, not warnings. Two events changing the same thing in overlapping windows would restore
   each other's sale prices.
8. **The menu change copies another menu's links.** The merchant builds the sale menu in Menus, so there's no
   second menu editor.
9. **Times are entered in the browser's time zone**, as in the rest of the admin. They're stored as instants.
10. **Previews show changes that can't apply as skipped.** The check reports them.

## Needs native review

The Arabic strings in these files:
- `web/admin/src/locales/launchpad.ar.ts`;
- the `tsch.*` keys in `themes.ar.ts`;
- the `vis.*hide*` keys in `content.ar.ts`;
- `product.unpublish_at*` in `catalog.ar.ts`;
- `ar/help/marketing/launchpad.mdx`.
