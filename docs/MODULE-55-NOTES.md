# V2 module 55: flow automation (build notes)

Spec: `specs-v2/55_flow_automation.txt`. Deferred items are also in `docs/DEFERRED.md`.

## Where things are

- **Migration** `202611300089_workflows.sql`: `workflows` (status draft/active/paused, the current version, the
  trigger key for fast matching, who turned it on, why it was paused, the next scheduled run, how far abandoned
  checkouts were looked at), `workflow_versions` (the definition as JSON), `workflow_runs` (once per version and event,
  depth, test, the resume cursor and saved step outputs, `wake_at`), `workflow_run_steps` (each step's input, output
  and error). The audit actor type `workflow`. Plan limits `workflows` (active at once: Starter 5, Basic 10, Grow 50,
  Advanced 200) and `workflow_runs` (a month: 1,000 / 5,000 / 50,000 / 500,000).
- **Permission** (03): `automation.manage`. Admin and store manager have it (they're built from all permissions); no
  new system role.
- **Package** `internal/flows`:
  - `definition.go`: the definition (trigger, steps: condition / action / wait / foreach), the triggers with the
    values each offers, the actions with their inputs, and `Validate`.
  - `eval.go`: conditions (`all`/`any` groups, typed comparisons, list `any`/`all`/`none` with a `where`), and
    `{{path}}` values in action inputs.
  - `engine.go`: the outbox subscriber, starting runs, the run job (`flows.run`), the runner (resumes from its cursor
    after a wait), loading the record, and the minute sweep (`flows.sweep`: waits, schedules, abandoned checkouts,
    30-day cleanup).
  - `actions.go`: every action, through the owning services (orders, customers, catalog, inventory, discounts,
    notify) so permissions, audit and events apply as for staff.
  - `service.go` / `handler.go`: the admin API; `templates.go`: the 8 templates.
- **Wiring**: `internal/app` (`Services.Flows`), `cmd/worker` (subscriber, run worker, sweep worker and periodic
  job), the admin router.
- **API** (store, `automation.manage`): `GET/POST /workflows`, `GET /workflows/catalog`, `GET/PUT/DELETE
  /workflows/{id}`, `POST /workflows/{id}/activate|pause|test|run`, `GET /workflows/{id}/runs`, `GET
  /workflow-runs/{id}`, `POST /workflow-runs/{id}/cancel`. Not on the public Admin API (no app scope).
- **Admin**: Growth › Workflows (`web/admin/src/routes/workflows/Workflows.tsx`, `lib/workflows.ts`), "Run workflow"
  on the product and customer lists (bulk) and the order page (`components/RunWorkflow.tsx`).
- **Payments**: cash on delivery's "Not for customers tagged" (`CODSettings.BlockedTags`), matched by account, email
  or phone at checkout (`checkout.buyerTags`). It completes the "tag COD refusers and block COD" template.
- **Help**: `marketing/workflows` (English, Arabic).
- **Tests**: `internal/flows/flows_test.go` (templates valid, conditions, validation, schedules);
  `internal/adminapi/flows_test.go` (a hold on order creation with the step log and audit actor, once per event, the
  loop guard, manual runs, waits and resume, versions, cancel, tests that act on nothing, schedules, the signed HTTP
  request, validation on activation, permissions, the plan limit, COD hidden for a tagged buyer).

## Decisions

- **Who a workflow acts as**: the staff member who turned it on, with their permissions checked again on every run.
  If they leave or lose `automation.manage`, the run fails with that reason until someone turns it on again. Changes
  show as "Workflow: name" (audit actor `workflow`, id `<workflow>:<depth>`).
- **Loop guard**: an event caused by a workflow's own action carries the workflow actor and its depth; a run is not
  started past depth 3, and the workflow is paused (`paused_reason = loop`). More than 100 runs a minute pauses it too
  (`rate`). Both notify staff with `automation.manage` and write an audit row.
- **Once per event**: a unique `(store, version, event_id)`; abandoned checkouts use the checkout id as the event.
- **Abandoned checkouts** are picked up by the sweep (checkouts abandoned since the workflow last looked), not from an
  event, since abandonment is a time passing, not a change.
- **Waits** save the cursor and the earlier steps' outputs; the record is loaded again on resume, so later steps see
  its latest state. Waits aren't allowed inside loops (a loop runs in one go). A test run skips waits.
- **Tests** check conditions on a real record and record each action's rendered input as "skipped": nothing changes.
- **Drafts save unfinished**: validation runs on turning on (and on a test or manual run), so the editor can save a
  half-built workflow.
- **Versions**: every save of the definition is a new version; a waiting run finishes on its own.
- **Editor**: a vertical step tree (trigger, then steps with Then/Otherwise branches and loop bodies), not a free
  canvas. It shows the same structure, reads well on a phone and in Arabic, and needs no layout storage. A canvas
  view can be added on the same definition.
- **Runs table**: not partitioned; runs older than 30 days (finished) are deleted by the sweep. Partitioning can come
  with volume (the delete is by `started_at`, already indexed).
- **Queue**: run jobs use the default queue with 3 attempts. Per-store concurrency isn't enforced yet (see deferred).
- **HTTP request**: `https://` only, through `netsafe` (no private addresses, at every redirect), 4 KB of the answer
  kept, optional HMAC signature `X-Sooquna-Signature: sha256=…`.
- **Marketing flows (27)** stay on their own engine for now (they track sends and attributed sales); the recipes map
  onto workflow templates when they move.

## Deferred (also in DEFERRED.md)

- Moving the marketing automations (27) onto this engine.
- "Capture payment" (no gateway with separate authorization and capture yet).
- "Hold if risk is high" (no risk score yet); the COD hold template covers the common case.
- "Dispute opened" trigger (no disputes module).
- WhatsApp to staff and customer WhatsApp templates as actions (58).
- Per-store concurrency on the run queue.
- "Run workflow" on the order list (it has no row selection yet; it's on the order page).
