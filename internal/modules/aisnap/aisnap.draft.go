package aisnap

import (
	"context"
	"strings"
	"time"

	"servd/backend/internal/platform/httpx"

	"github.com/google/uuid"
)

const (
	// maxPages caps one session (matches the client's 10-file rule).
	maxPages = 10
	// maxDrafts caps unfinished drafts per business, so abandoned sessions can't pile up.
	maxDrafts = 5
	// draftTTL is how long an untouched draft is kept before the Mongo TTL index removes it.
	draftTTL = 7 * 24 * time.Hour
	// staleExtracting is how long a read may run before the owner can retry it.
	staleExtracting = 10 * time.Minute
)

// DraftReq starts a photo session. Everything is optional; the name/group can also be given at submit.
type DraftReq struct {
	BranchID    *string `json:"branchId"`
	MenuGroupID *string `json:"menuGroupId"`
	MenuName    string  `json:"menuName"`
}

// AddPageReq appends one uploaded page (its stored reference/URL) to a draft.
type AddPageReq struct {
	Ref string `json:"ref"`
}

// ReorderReq lists the current page indexes in their new order (a permutation of 0..n-1).
type ReorderReq struct {
	Order []int `json:"order"`
}

// SubmitReq sends a draft to be read. Name/group/hint may be set or changed here.
type SubmitReq struct {
	MenuGroupID *string `json:"menuGroupId"`
	MenuName    string  `json:"menuName"`
	Hint        string  `json:"hint"`
}

// draftFor loads a job the caller owns and requires it to still be a draft.
func (s *service) draftFor(ctx context.Context, businessID uuid.UUID, id string) (jobDoc, *httpx.Failure) {
	job, found, err := s.repo.Get(ctx, businessID.String(), id)
	if err != nil {
		f := httpx.NewFailure(CodePersist).WithDiagnostic("get job: " + err.Error())
		return jobDoc{}, &f
	}
	if !found {
		f := httpx.NewFailure(CodeJobNotFound)
		return jobDoc{}, &f
	}
	if job.Status != StatusDraft {
		f := httpx.NewFailure(CodeNotDraft)
		return jobDoc{}, &f
	}
	return job, nil
}

func (s *service) saveDraft(ctx context.Context, job jobDoc) error {
	now := s.now().UTC()
	exp := now.Add(draftTTL)
	job.UpdatedAt, job.DraftExpiresAt = now, &exp // every change extends the draft's life
	job.SourceImageRefs = refsOf(job.Pages)
	return s.repo.Update(ctx, job)
}

func refsOf(p []pageDoc) []string {
	out := make([]string, 0, len(p))
	for _, x := range p {
		out = append(out, x.Ref)
	}
	return out
}

func okRef(ref string) bool {
	return strings.HasPrefix(ref, "https://") || strings.HasPrefix(ref, "http://")
}

// CreateDraft starts an empty photo session (status draft).
func (s *service) CreateDraft(ctx context.Context, businessID uuid.UUID, req DraftReq) httpx.ServiceResult[JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[JobView](*c)
	}
	existing, err := s.repo.List(ctx, businessID.String(), 100)
	if err != nil {
		return persist[JobView]("list jobs", err)
	}
	drafts := 0
	for _, j := range existing {
		if j.Status == StatusDraft {
			drafts++
		}
	}
	if drafts >= maxDrafts {
		return fail[JobView](CodeTooManyDrafts)
	}
	now := s.now().UTC()
	exp := now.Add(draftTTL)
	job := jobDoc{
		ID: uuid.NewString(), BusinessID: businessID.String(), BranchID: req.BranchID, MenuGroupID: req.MenuGroupID,
		MenuName: strings.TrimSpace(req.MenuName), Status: StatusDraft, SourceImageRefs: []string{}, Pages: []pageDoc{},
		Extracted: []extractedCat{}, PublishedItemIDs: []string{}, CreatedAt: now, UpdatedAt: now, DraftExpiresAt: &exp,
	}
	if err := s.repo.Insert(ctx, job); err != nil {
		return persist[JobView]("insert draft", err)
	}
	return httpx.Ok(toJobView(job, s.currency), CodeDraftCreated)
}

// AddPage appends an uploaded page to a draft (the client uploads first, then registers the reference).
func (s *service) AddPage(ctx context.Context, businessID uuid.UUID, id string, req AddPageReq) httpx.ServiceResult[JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[JobView](*c)
	}
	ref := strings.TrimSpace(req.Ref)
	if !okRef(ref) {
		return httpx.Err[JobView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"ref": "must be an uploaded file URL"}))
	}
	job, f := s.draftFor(ctx, businessID, id)
	if f != nil {
		return httpx.Err[JobView](*f)
	}
	if len(job.Pages) >= maxPages {
		return fail[JobView](CodeTooManyPages)
	}
	for _, p := range job.Pages {
		if p.Ref == ref { // idempotent: re-registering the same upload is a no-op
			return httpx.Ok(toJobView(job, s.currency), CodeDraftUpdated)
		}
	}
	job.Pages = append(job.Pages, pageDoc{Ref: ref})
	if err := s.saveDraft(ctx, job); err != nil {
		return persist[JobView]("add page", err)
	}
	return httpx.Ok(toJobView(job, s.currency), CodeDraftUpdated)
}

// AttachPhoto adds a page to a business's draft on behalf of the phone handoff (the public phone routes). It is the
// same operation as AddPage without the plan check (the owner who minted the session already passed it).
func (s *service) AttachPhoto(ctx context.Context, businessID uuid.UUID, id, ref string) error {
	res := s.AddPage(ctx, businessID, id, AddPageReq{Ref: ref})
	if !res.IsOk() {
		return res.Failure()
	}
	return nil
}

// RemovePage drops one page of a draft by its index.
func (s *service) RemovePage(ctx context.Context, businessID uuid.UUID, id string, index int) httpx.ServiceResult[JobView] {
	job, f := s.draftFor(ctx, businessID, id)
	if f != nil {
		return httpx.Err[JobView](*f)
	}
	if index < 0 || index >= len(job.Pages) {
		return httpx.Err[JobView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"index": "no such page"}))
	}
	job.Pages = append(job.Pages[:index], job.Pages[index+1:]...)
	if err := s.saveDraft(ctx, job); err != nil {
		return persist[JobView]("remove page", err)
	}
	return httpx.Ok(toJobView(job, s.currency), CodeDraftUpdated)
}

// ReorderPages sets the page order. `order` must be a permutation of the current indexes.
func (s *service) ReorderPages(ctx context.Context, businessID uuid.UUID, id string, req ReorderReq) httpx.ServiceResult[JobView] {
	job, f := s.draftFor(ctx, businessID, id)
	if f != nil {
		return httpx.Err[JobView](*f)
	}
	n := len(job.Pages)
	seen := make([]bool, n)
	if len(req.Order) != n {
		return httpx.Err[JobView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"order": "must list every page once"}))
	}
	next := make([]pageDoc, 0, n)
	for _, idx := range req.Order {
		if idx < 0 || idx >= n || seen[idx] {
			return httpx.Err[JobView](httpx.NewFailure(CodeValidation).WithFields(map[string]string{"order": "must list every page once"}))
		}
		seen[idx] = true
		next = append(next, job.Pages[idx])
	}
	job.Pages = next
	if err := s.saveDraft(ctx, job); err != nil {
		return persist[JobView]("reorder pages", err)
	}
	return httpx.Ok(toJobView(job, s.currency), CodeDraftUpdated)
}

// SubmitDraft turns a draft into an `extracting` job and queues the read (same async path as CreateJob).
func (s *service) SubmitDraft(ctx context.Context, businessID uuid.UUID, id string, req SubmitReq) httpx.ServiceResult[JobView] {
	if c := s.ensureEntitled(ctx, businessID); c != nil {
		return fail[JobView](*c)
	}
	job, f := s.draftFor(ctx, businessID, id)
	if f != nil {
		return httpx.Err[JobView](*f)
	}
	if len(job.Pages) == 0 {
		return fail[JobView](CodeNoImages)
	}
	if v := strings.TrimSpace(req.MenuName); v != "" {
		job.MenuName = v
	}
	if req.MenuGroupID != nil {
		job.MenuGroupID = req.MenuGroupID
	}
	job.Hint = strings.TrimSpace(req.Hint)
	job.Status = StatusExtracting
	job.DraftExpiresAt = nil // no longer a draft: the TTL must not delete it
	job.SourceImageRefs = refsOf(job.Pages)
	job.UpdatedAt = s.now().UTC()
	if err := s.repo.Update(ctx, job); err != nil {
		return persist[JobView]("submit draft", err)
	}
	if err := s.queue.Push(ctx, ExtractionJob{
		JobID: job.ID, BusinessID: businessID.String(), ImageRefs: job.SourceImageRefs, Currency: string(s.currency), Hint: job.Hint,
	}); err != nil {
		return s.failJob(ctx, job, CodeExtractFailed, "enqueue extraction: "+err.Error())
	}
	return httpx.Ok(toJobView(job, s.currency), CodeJobQueued)
}

// RetryJob re-reads a FAILED job from its stored pages — no re-upload. Only failed jobs are retryable.
func (s *service) RetryJob(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[JobView] {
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
	// Retryable: a failed read, or one stuck "extracting" for over staleExtracting (a worker restart/crash loses the
	// in-flight queue item, and the job would otherwise sit there forever).
	stale := job.Status == StatusExtracting && s.now().Sub(job.UpdatedAt) > staleExtracting
	if (job.Status != StatusFailed && !stale) || len(job.SourceImageRefs) == 0 {
		return fail[JobView](CodeNotRetryable)
	}
	job.Status = StatusExtracting
	job.FailureReason = ""
	for i := range job.Pages {
		job.Pages[i].Outcome = ""
	}
	job.UpdatedAt = s.now().UTC()
	if err := s.repo.Update(ctx, job); err != nil {
		return persist[JobView]("retry job", err)
	}
	if err := s.queue.Push(ctx, ExtractionJob{
		JobID: job.ID, BusinessID: businessID.String(), ImageRefs: job.SourceImageRefs, Currency: string(s.currency), Hint: job.Hint,
	}); err != nil {
		return s.failJob(ctx, job, CodeExtractFailed, "enqueue extraction: "+err.Error())
	}
	return httpx.Ok(toJobView(job, s.currency), CodeJobQueued)
}

// DiscardDraft deletes an unsubmitted draft.
func (s *service) DiscardDraft(ctx context.Context, businessID uuid.UUID, id string) httpx.ServiceResult[struct{}] {
	if _, f := s.draftFor(ctx, businessID, id); f != nil {
		return httpx.Err[struct{}](*f)
	}
	if err := s.repo.Delete(ctx, businessID.String(), id); err != nil {
		return persist[struct{}]("delete draft", err)
	}
	return httpx.Ok(struct{}{}, CodeDraftGone)
}
