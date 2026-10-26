package media

import (
	"github.com/google/uuid"
	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"

	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// ---------- job args ----------

type ProcessArgs struct {
	jobs.Store
	AssetID uuid.UUID `json:"asset_id"`
}

func (ProcessArgs) Kind() string { return "media.process" }
func (ProcessArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueMedia, MaxAttempts: 5}
}

// AVIFArgs generates AVIF renditions after the asset is already usable (AVIF
// encoding is slow; specs 24 §2 "async lower priority").
type AVIFArgs struct {
	jobs.Store
	AssetID uuid.UUID `json:"asset_id"`
}

func (AVIFArgs) Kind() string { return "media.avif" }
func (AVIFArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueMedia, Priority: 4, MaxAttempts: 3}
}

type ImportArgs struct {
	jobs.Store
	AssetID uuid.UUID `json:"asset_id"`
	URL     string    `json:"url"`
}

func (ImportArgs) Kind() string { return "media.import" }
func (ImportArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: QueueMedia, MaxAttempts: 3}
}

// QueueMedia isolates CPU-heavy image work from emails and webhooks.
const QueueMedia = "media"

// CleanupArgs runs the cross-store media cleanup (mediaproc.CleanupWorker).
type CleanupArgs struct{}

func (CleanupArgs) Kind() string { return "media.cleanup" }

// PurgeArgs removes deleted files for good: their stored objects and their
// rows (mediaproc.PurgeWorker). Queued right after a delete, and every
// minute in case a delete didn't queue one (products' files).
type PurgeArgs struct{}

func (PurgeArgs) Kind() string { return "media.purge" }
func (PurgeArgs) InsertOpts() river.InsertOpts {
	// One waiting purge is enough; a delete during a running one is caught by
	// the next.
	return river.InsertOpts{UniqueOpts: river.UniqueOpts{ByArgs: true, ByState: []rivertype.JobState{
		rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning, rivertype.JobStateScheduled}}}
}
