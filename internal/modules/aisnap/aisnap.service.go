package aisnap

import (
	"context"
	"log/slog"
	"time"

	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/logging"
	"servd/backend/internal/platform/money"
	"servd/backend/internal/platform/providers"

	"github.com/google/uuid"
)

// lowConfidence flags a dish for owner attention in review (RFC §3h.ii flags[]).
const lowConfidence = 0.80

type service struct {
	repo      Repository
	vision    Vision
	gate      FeatureGate
	publisher MenuPublisher
	outbox    Outbox
	currency  money.Currency
	log       *slog.Logger
	now       func() time.Time
}

func NewService(repo Repository, vision Vision, gate FeatureGate, publisher MenuPublisher, outbox Outbox, currency string, log *slog.Logger) *service {
	cur := money.Currency(currency)
	if currency == "" {
		cur = money.NGN
	}
	return &service{repo: repo, vision: vision, gate: gate, publisher: publisher, outbox: outbox, currency: cur, log: log, now: time.Now}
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

// CreateJob stores the uploaded job then runs extraction. The mock vision provider is synchronous,
// so v1 extracts inline and returns the job already in `review`; a real vision provider that is slow
// would be offloaded to the worker (the job would return `extracting` and an SSE event would carry
// it to review). Either way the review screen reads the same job.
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

	// extract via the active vision provider (mock→real). A failure flips the job to failed.
	vision, err := s.vision.Vision(ctx)
	if err != nil {
		return s.failJob(ctx, job, "select vision provider: "+err.Error())
	}
	cats, extractErr := s.extract(ctx, vision, req.ImageRefs)
	if extractErr != nil {
		return s.failJob(ctx, job, "extract: "+extractErr.Error())
	}

	job.Extracted = cats
	job.Status = StatusReview
	job.UpdatedAt = s.now().UTC()
	if err := s.repo.Update(ctx, job); err != nil {
		return persist[JobView]("save extraction", err)
	}
	bid := businessID
	_ = s.outbox.Enqueue(ctx, EventJobExtracted, &bid, nil, jobEventPayload{
		JobID: job.ID, Status: job.Status, DishCount: countDishes(cats),
	})
	return httpx.Ok(toJobView(job, s.currency), CodeJobCreated)
}

// extract runs the vision provider over each image and folds the dishes into a single "Scanned
// menu" category (the mock returns a flat dish list; a real provider that returns sections would be
// mapped to multiple categories here). Low-confidence dishes get a review flag.
func (s *service) extract(ctx context.Context, vision providers.MenuVision, imageRefs []string) ([]extractedCat, error) {
	cat := extractedCat{Name: "Scanned menu", Dishes: []extractedDish{}}
	for _, ref := range imageRefs {
		res, err := vision.Extract(ctx, ref)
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

func (s *service) failJob(ctx context.Context, job jobDoc, reason string) httpx.ServiceResult[JobView] {
	job.Status = StatusFailed
	job.FailureReason = reason
	job.UpdatedAt = s.now().UTC()
	_ = s.repo.Update(ctx, job)
	logging.FromContext(ctx, s.log).Warn("aisnap job failed", "job", job.ID, "reason", reason)
	bid, _ := uuid.Parse(job.BusinessID)
	_ = s.outbox.Enqueue(ctx, EventJobFailed, &bid, nil, jobEventPayload{JobID: job.ID, Status: StatusFailed, Reason: reason})
	return fail[JobView](CodeExtractFailed)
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
