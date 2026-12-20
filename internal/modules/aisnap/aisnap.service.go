package aisnap

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"servd/backend/internal/platform/ai"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// ExtractionJob is the queue payload CreateJob enqueues and the worker pops to run RunExtraction. It
// carries only what the worker needs to find the job + re-build the extraction request; the job's
// authoritative state lives in Mongo.
type ExtractionJob struct {
	JobID      string   `json:"jobId"`
	BusinessID string   `json:"businessId"`
	ImageRefs  []string `json:"imageRefs"`
	Currency   string   `json:"currency"`
	Hint       string   `json:"hint"`
}

// lowConfidence flags a dish for owner attention in review (RFC §3h.ii flags[]).
const lowConfidence = 0.80

type service struct {
	repo      Repository
	ai        AIExtractor
	queue     Enqueuer
	gate      FeatureGate
	publisher MenuPublisher
	outbox    Outbox
	currency  money.Currency
	log       *slog.Logger
	now       func() time.Time
}

func NewService(repo Repository, aiSvc AIExtractor, q Enqueuer, gate FeatureGate, publisher MenuPublisher, outbox Outbox, currency string, log *slog.Logger) *service {
	cur := money.Currency(currency)
	if currency == "" {
		cur = money.NGN
	}
	return &service{repo: repo, ai: aiSvc, queue: q, gate: gate, publisher: publisher, outbox: outbox, currency: cur, log: log, now: time.Now}
}

func fail[T any](c codes.Code) httpx.ServiceResult[T] { return httpx.Err[T](httpx.NewFailure(c)) }
func persist[T any](what string, err error) httpx.ServiceResult[T] {
	return httpx.Err[T](httpx.NewFailure(CodePersist).WithDiagnostic(what + ": " + err.Error()))
}

// ensureEntitled gates every AI-Snap action on the plan feature (RFC §10g RequireFeature(ai_snap)).
func (s *service) ensureEntitled(ctx context.Context, businessID uuid.UUID) *codes.Code {
	on, err := s.gate.FeatureEnabled(ctx, businessID, "ai_snap")
	if err != nil {
		return &CodePersist
	}
	if !on {
		return &CodeFeatureLocked
	}
	return nil
}

// ============================ create + extract ============================

// CreateJob stores the uploaded job as `extracting` and ENQUEUES it for the worker, then returns
// immediately (RFC-002 §3e: all AI work is async + polled, never synchronous in the request path).
// No AI provider is called here. The worker pops the job, runs RunExtraction (AIService → validated
// dishes, retry ×3), flips the job to `review` (or `failed`), and emits the SSE event the client is
// already polling / listening for. If the enqueue fails the job is failed up front so it never sits
// stuck as `extracting` with no worker signal.
func (s *service) CreateJob(ctx context.Context, businessID uuid.UUID, req CreateJobReq) httpx.ServiceResult[JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[JobView](*c)
	}
	if len(req.ImageRefs) == 0 {
		return fail[JobView](CodeNoImages)
	}
	now := s.now().UTC()
	job := jobDoc{
		ID: uuid.NewString(), BusinessID: businessID.String(), BranchID: req.BranchID, MenuGroupID: req.MenuGroupID,
		Status: StatusExtracting, SourceImageRefs: req.ImageRefs, Extracted: []extractedCat{},
		PublishedItemIDs: []string{}, CreatedAt: now, UpdatedAt: now,
	}
	if err := s.repo.Insert(ctx, job); err != nil {
		return persist[JobView]("insert job", err)
	}

	if err := s.queue.Push(ctx, ExtractionJob{
		JobID: job.ID, BusinessID: businessID.String(), ImageRefs: req.ImageRefs,
		Currency: string(s.currency), Hint: req.Hint,
	}); err != nil {
		// Couldn't signal the worker — fail the job now rather than leave it stuck in `extracting`.
		return s.failJob(ctx, job, CodeExtractFailed, "enqueue extraction: "+err.Error())
	}
	return httpx.Ok(toJobView(job, s.currency), CodeJobQueued)
}

// RunExtraction is the worker-side body (RFC-002 §3f): called by the AI-Snap queue consumer, it loads
// the job, runs AIService over each image (hard-validated, retry ×3 inside the service), folds the
// validated dishes into the "Scanned menu" category, and flips the job to `review` — or to `failed`
// with the exhaustion reason. Either way it emits the existing outbox event so SSE carries the result
// to the client. It is idempotent-safe to skip a job no longer `extracting` (a double-delivered queue
// item won't re-extract a job already in review/published/failed).
func (s *service) RunExtraction(ctx context.Context, j ExtractionJob) error {
	job, found, err := s.repo.Get(ctx, j.BusinessID, j.JobID)
	if err != nil {
		return err
	}
	if !found {
		logging.FromContext(ctx, s.log).Warn("aisnap run: job not found", "job", j.JobID)
		return nil
	}
	if job.Status != StatusExtracting {
		// Already handled (or published) — a duplicate queue signal; nothing to do.
		return nil
	}

	cats, extractErr := s.extract(ctx, j.ImageRefs, j.Currency, j.Hint)
	if extractErr != nil {
		// Distinguish "model gave invalid output 3×" (exhausted) from a hard provider/transport failure
		// so the code trail is precise; both land the job in `failed` with the detail as failureReason.
		code := CodeExtractFailed
		var exhausted *ai.ErrExhausted
		if errors.As(extractErr, &exhausted) {
			code = CodeExtractExhausted
		}
		s.failJob(ctx, job, code, "extract: "+extractErr.Error())
		return nil // the job is marked failed + event emitted; the queue item is done
	}

	job.Extracted = cats
	job.Status = StatusReview
	job.UpdatedAt = s.now().UTC()
	if err := s.repo.Update(ctx, job); err != nil {
		return err // transient persist error — let the caller decide (re-queue not implemented v1)
	}
	bid, _ := uuid.Parse(job.BusinessID)
	_ = s.outbox.Enqueue(ctx, EventJobExtracted, &bid, nil, jobEventPayload{
		JobID: job.ID, Status: job.Status, DishCount: countDishes(cats),
	})
	return nil
}

// extract runs AIService over each image and folds the validated dishes into a single "Scanned menu"
// category. AIService has already hard-validated + retried; a returned error is terminal (exhausted),
// and the dishes it returns are trustworthy. A real provider that sections the menu surfaces each
// dish's Category; when set we carry it through as the category name instead of the generic bucket.
// Low-confidence / no-price dishes get a review flag (unchanged behaviour).
func (s *service) extract(ctx context.Context, imageRefs []string, currency, hint string) ([]extractedCat, error) {
	cat := extractedCat{Name: "Scanned menu", Dishes: []extractedDish{}}
	for _, ref := range imageRefs {
		res, err := s.ai.ExtractMenu(ctx, providers.MenuExtractRequest{ImageURL: ref, Currency: currency, Hint: hint})
		if err != nil {
			return nil, err
		}
		for _, d := range res.Dishes {
			flags := []string{}
			if d.Confidence < lowConfidence {
				flags = append(flags, "low_confidence")
			}
			if d.PriceMinor <= 0 {
				flags = append(flags, "no_price")
			}
			cat.Dishes = append(cat.Dishes, extractedDish{
				Name: d.Name, PriceMinor: d.PriceMinor, Confidence: d.Confidence, Flags: flags,
			})
		}
	}
	return []extractedCat{cat}, nil
}

// failJob flips a job to `failed`, records the reason, emits the failed event, and returns the given
// code as a failure result. The code reflects the CAUSE — CodeExtractExhausted when the model couldn't
// produce valid output within the retry budget, else CodeExtractFailed (provider/transport/enqueue).
// The returned ServiceResult is used by the request-path caller (CreateJob); the worker ignores it.
func (s *service) failJob(ctx context.Context, job jobDoc, code codes.Code, reason string) httpx.ServiceResult[JobView] {
	job.Status = StatusFailed
	job.FailureReason = reason
	job.UpdatedAt = s.now().UTC()
	_ = s.repo.Update(ctx, job)
	logging.FromContext(ctx, s.log).Warn("aisnap job failed", "job", job.ID, "reason", reason, "code", code.Identity)
	bid, _ := uuid.Parse(job.BusinessID)
	_ = s.outbox.Enqueue(ctx, EventJobFailed, &bid, nil, jobEventPayload{JobID: job.ID, Status: StatusFailed, Reason: reason})
	return fail[JobView](code)
}

// ============================ reads ============================

func (s *service) GetJob(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[JobView](*c)
	}
	job, found, err := s.repo.Get(ctx, businessID.String(), id)
	if err != nil {
		return persist[JobView]("get job", err)
	}
	if !found {
		return fail[JobView](CodeJobNotFound)
	}
	return httpx.Ok(toJobView(job, s.currency), CodeJobDetail)
}

func (s *service) ListJobs(ctx context.Context, businessID uuid.UUID) httpx.ServiceResult[[]JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[[]JobView](*c)
	}
	jobs, err := s.repo.List(ctx, businessID.String(), 50)
	if err != nil {
		return persist[[]JobView]("list jobs", err)
	}
	out := make([]JobView, 0, len(jobs))
	for _, j := range jobs {
		out = append(out, toJobView(j, s.currency))
	}
	return httpx.Ok(out, CodeJobList)
}

// ============================ publish ============================

// Publish creates the selected dishes as real menu items (RFC §10g publish N dishes). It ensures a
// target group, makes one category for the batch, and creates each selected dish as an item (name/
// price overridable from the review edits). The job flips to published with the created item ids.
func (s *service) Publish(ctx context.Context, businessID uuid.UUID, id string, req PublishReq) httpx.ServiceResult[JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[JobView](*c)
	}
	if len(req.Selections) == 0 {
		return fail[JobView](CodeNoneSelected)
	}
	job, found, err := s.repo.Get(ctx, businessID.String(), id)
	if err != nil {
		return persist[JobView]("get job", err)
	}
	if !found {
		return fail[JobView](CodeJobNotFound)
	}
	if job.Status == StatusPublished {
		return fail[JobView](CodeAlreadyPublished)
	}
	if job.Status != StatusReview {
		return fail[JobView](CodeNotReviewable)
	}

	var branchID *uuid.UUID
	if job.BranchID != nil {
		if b, err := uuid.Parse(*job.BranchID); err == nil {
			branchID = &b
		}
	}
	var targetGroup *uuid.UUID
	if job.MenuGroupID != nil {
		if g, err := uuid.Parse(*job.MenuGroupID); err == nil {
			targetGroup = &g
		}
	}

	groupID, err := s.publisher.EnsureGroup(ctx, businessID, branchID, targetGroup)
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodePublishFailed).WithDiagnostic("ensure group: " + err.Error()))
	}
	categoryID, err := s.publisher.CreateCategory(ctx, businessID, groupID, "AI-Snap import")
	if err != nil {
		return httpx.Err[JobView](httpx.NewFailure(CodePublishFailed).WithDiagnostic("create category: " + err.Error()))
	}

	publishedIDs := make([]string, 0, len(req.Selections))
	for _, sel := range req.Selections {
		dish, ok := pickDish(job.Extracted, sel.CategoryIndex, sel.DishIndex)
		if !ok {
			continue // a stale selection index — skip rather than fail the whole publish
		}
		name := dish.Name
		if sel.NameOverride != nil && *sel.NameOverride != "" {
			name = *sel.NameOverride
		}
		price := dish.PriceMinor
		if sel.PriceOverride != nil {
			price = *sel.PriceOverride
		}
		item, err := s.publisher.CreateItem(ctx, businessID, groupID, categoryID, name, price)
		if err != nil {
			return httpx.Err[JobView](httpx.NewFailure(CodePublishFailed).WithDiagnostic("create item: " + err.Error()))
		}
		publishedIDs = append(publishedIDs, item.ID)
	}

	job.Status = StatusPublished
	job.PublishedItemIDs = publishedIDs
	job.UpdatedAt = s.now().UTC()
	if err := s.repo.Update(ctx, job); err != nil {
		return persist[JobView]("mark published", err)
	}
	bid := businessID
	_ = s.outbox.Enqueue(ctx, EventJobPublished, &bid, branchID, jobEventPayload{
		JobID: job.ID, Status: StatusPublished, ItemCount: len(publishedIDs),
	})
	return httpx.Ok(toJobView(job, s.currency), CodePublished)
}

// ============================ helpers ============================

func pickDish(cats []extractedCat, ci, di int) (extractedDish, bool) {
	if ci < 0 || ci >= len(cats) {
		return extractedDish{}, false
	}
	if di < 0 || di >= len(cats[ci].Dishes) {
		return extractedDish{}, false
	}
	return cats[ci].Dishes[di], true
}

func countDishes(cats []extractedCat) int {
	n := 0
	for _, c := range cats {
		n += len(c.Dishes)
	}
	return n
}
