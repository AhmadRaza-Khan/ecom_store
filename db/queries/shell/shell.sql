-- name: ListViews :many
SELECT * FROM saved_views
WHERE resource = $1 AND (is_shared OR owner_user_id = $2)
ORDER BY position, created_at;

-- name: InsertView :one
INSERT INTO saved_views (store_id, id, resource, name, filters, sort, columns, is_shared, owner_user_id, position)
VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9,
  (SELECT coalesce(max(position), -1) + 1 FROM saved_views WHERE resource = $3))
RETURNING *;

-- name: GetView :one
SELECT * FROM saved_views WHERE id = $1;

-- name: UpdateView :one
UPDATE saved_views SET name = $2, filters = $3, sort = $4, columns = $5, is_shared = $6, position = $7,
  version = version + 1
WHERE id = $1 AND version = $8
RETURNING *;

-- name: DeleteView :execrows
DELETE FROM saved_views WHERE id = $1;

-- name: InsertBulkJob :one
INSERT INTO bulk_jobs (store_id, id, kind, total, params, created_by)
VALUES ($1, $2, $3, $4, $5, $6)
RETURNING *;

-- name: ListBulkJobs :many
SELECT * FROM bulk_jobs ORDER BY created_at DESC LIMIT 50;

-- name: GetBulkJob :one
SELECT * FROM bulk_jobs WHERE id = $1;

-- name: StartBulkJob :one
UPDATE bulk_jobs SET status = 'running' WHERE id = $1 AND status = 'queued' RETURNING *;

-- name: BulkJobProgress :one
UPDATE bulk_jobs SET progress = $2 WHERE id = $1 AND status = 'running' RETURNING status;

-- name: FinishBulkJob :exec
UPDATE bulk_jobs SET status = $2, result = $3, error = $4, progress = CASE WHEN $2 = 'succeeded'::bulk_job_status THEN total ELSE progress END,
  finished_at = now()
WHERE id = $1 AND status IN ('queued', 'running');

-- name: CancelBulkJob :execrows
UPDATE bulk_jobs SET status = 'cancelled', finished_at = now()
WHERE id = $1 AND status IN ('queued', 'running');
