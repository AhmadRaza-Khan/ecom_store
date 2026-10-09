-- Platform billing (sooquna_platform pool).

-- name: GetPlanByKey :one
SELECT * FROM plans WHERE key = $1;

-- name: GetPlan :one
SELECT * FROM plans WHERE id = $1;

-- name: ListPublicPlans :many
SELECT * FROM plans WHERE active AND visible_public ORDER BY sort;

-- name: InsertSubscription :one
INSERT INTO subscriptions (id, store_id, plan_id, status, current_period_start, current_period_end, trial_ends_at)
VALUES ($1, $2, $3, $4, $5, $6, $7)
ON CONFLICT (store_id) DO UPDATE SET store_id = excluded.store_id  -- idempotent: return existing
RETURNING *;

-- name: GetSubscriptionByStore :one
SELECT * FROM subscriptions WHERE store_id = $1;

-- name: ChangeSubscriptionPlan :one
UPDATE subscriptions SET plan_id = $2, status = $3, trial_ends_at = $4, current_period_start = $5,
  current_period_end = $6, trial_reminders_sent = 0, version = version + 1
WHERE store_id = $1
RETURNING *;

-- name: TrialsNeedingAction :many
-- Trials crossing a reminder threshold: 3 days left (1), 1 day left (2), ended (3).
SELECT s.*, st.org_id, st.name AS store_name FROM subscriptions s JOIN stores st ON st.id = s.store_id
WHERE s.status = 'trialing' AND s.trial_ends_at IS NOT NULL AND (
     (s.trial_reminders_sent < 1 AND s.trial_ends_at <= now() + interval '3 days')
  OR (s.trial_reminders_sent < 2 AND s.trial_ends_at <= now() + interval '1 day')
  OR (s.trial_reminders_sent < 3 AND s.trial_ends_at <= now()))
ORDER BY s.trial_ends_at
LIMIT 500;

-- name: SetTrialReminders :exec
UPDATE subscriptions SET trial_reminders_sent = $2 WHERE id = $1;

-- name: LockOrgForTrial :exec
-- Serializes concurrent store creation in one organization, so two requests
-- can't both see room under the trial cap.
SELECT id FROM organizations WHERE id = $1 FOR UPDATE;

-- name: CountActiveTrialsOfOrg :one
-- Trialing stores, plus stores still provisioning (their subscription is
-- created by the provisioning job, so they have none yet).
SELECT count(*) FROM stores st LEFT JOIN subscriptions s ON s.store_id = st.id
WHERE st.org_id = $1 AND NOT st.is_development
  AND (s.status = 'trialing' OR (s.id IS NULL AND st.status IN ('provisioning', 'trial')));
