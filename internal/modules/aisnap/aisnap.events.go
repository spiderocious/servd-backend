package aisnap

// Outbox event kinds (RFC §8, §10g — the review screen updates live via SSE/poll). Emitted when a
// job finishes extracting and when it publishes.
const (
	EventJobExtracted = "aisnap.job.extracted"
	EventJobPublished = "aisnap.job.published"
	EventJobFailed    = "aisnap.job.failed"
)

// jobEventPayload is the SSE body for AI-Snap job lifecycle events.
type jobEventPayload struct {
	JobID       string `json:"jobId"`
	Status      string `json:"status"`
	DishCount   int    `json:"dishCount,omitempty"`
	ItemCount   int    `json:"itemCount,omitempty"`
	Reason      string `json:"reason,omitempty"`
}
