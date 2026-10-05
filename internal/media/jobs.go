package media

import (
	"github.com/google/uuid"
	"github.com/riverqueue/river"

	"github.com/ecom-platform/ecom/internal/platform/jobs"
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
