package aisnap

import (
	"time"

	"servd/backend/internal/platform/money"
)

// Job statuses (RFC §3h.ii). uploaded → extracting → review → published, with failed as a terminal
// error state.
const (
	// StatusDraft is a photo session the owner hasn't submitted yet (photos added, nothing read). It survives a
	// refresh/crash, can be resumed from the Menus list, and expires after draftTTL.
	StatusDraft      = "draft"
	StatusUploaded   = "uploaded"
	StatusExtracting = "extracting"
	StatusReview     = "review"
	StatusPublished  = "published"
	StatusFailed     = "failed"
)

// --- Mongo document (RFC §3h.ii AiSnapJob) ---

// jobDoc is the stored AI-Snap job. bson tags map to the Mongo document; the _id is our own UUID
// string so the HTTP id and the Mongo id are the same value (no ObjectID leakage to the API).
type jobDoc struct {
	ID              string   `bson:"_id"`
	BusinessID      string   `bson:"business_id"`
	BranchID        *string  `bson:"branch_id,omitempty"`
	MenuGroupID     *string  `bson:"menu_group_id,omitempty"` // publish target (optional; new group if nil)
	MenuName        string   `bson:"menu_name,omitempty"`     // the name the owner typed for a NEW menu
	Status          string   `bson:"status"`
	SourceImageRefs []string `bson:"source_image_refs"`
	// Pages is the ordered page list of a draft (and, after submit, the per-page outcomes of the read).
	Pages []pageDoc `bson:"pages,omitempty"`
	// Hint is the owner's optional note to the reader; kept so a retry re-reads with the same hint.
	Hint string `bson:"hint,omitempty"`
	// DraftExpiresAt is set only while the job is a draft; a Mongo TTL index removes the document after it.
	DraftExpiresAt   *time.Time     `bson:"draft_expires_at,omitempty"`
	Extracted        []extractedCat `bson:"extracted"`
	PublishedItemIDs []string       `bson:"published_item_ids"`
	FailureReason    string         `bson:"failure_reason,omitempty"`
	CreatedAt        time.Time      `bson:"created_at"`
	UpdatedAt        time.Time      `bson:"updated_at"`
}

// pageDoc is one photo/PDF page. Outcome is empty until the read has run, then ok | not_menu | no_dishes | unreadable.
type pageDoc struct {
	Ref     string `bson:"ref"`
	Outcome string `bson:"outcome,omitempty"`
}

// Page outcomes recorded per page after the read.
const (
	OutcomeOK         = "ok"
	OutcomeNotMenu    = "not_menu"
	OutcomeNoDishes   = "no_dishes"
	OutcomeUnreadable = "unreadable"
)

// extractedCat groups extracted dishes under a category name (the vision model infers sections).
type extractedCat struct {
	Name   string          `bson:"name"`
	Dishes []extractedDish `bson:"dishes"`
}

// extractedDish is one dish the vision model found; flags carry low-confidence / needs-review hints.
type extractedDish struct {
	Name       string   `bson:"name"`
	PriceMinor int64    `bson:"price_minor"`
	Confidence float64  `bson:"confidence"`
	Flags      []string `bson:"flags"`
}

// --- wire requests ---

// CreateJobReq starts a job from one or more uploaded image references (already stored by the
// client upload step; we only take their refs/URLs). An optional menuGroupId targets an existing
// group; otherwise publish creates a new "AI-Snap import" group.
type CreateJobReq struct {
	ImageRefs   []string `json:"imageRefs"`
	BranchID    *string  `json:"branchId"`
	MenuGroupID *string  `json:"menuGroupId"`
	MenuName    string   `json:"menuName"` // name for the new menu when no menuGroupId is given
	Hint        string   `json:"hint"`     // optional owner hint passed to the model ("this is a drinks menu")
}

// PublishReq selects which extracted dishes (by category index + dish index) to publish. An empty
// selection publishes nothing (a 422); the client always sends the reviewed set.
type PublishReq struct {
	Selections []Selection `json:"selections"`
}

// Selection points at one extracted dish by its position in the job's extracted tree, optionally
// overriding the name/price the owner edited in review.
type Selection struct {
	CategoryIndex int     `json:"categoryIndex"`
	DishIndex     int     `json:"dishIndex"`
	NameOverride  *string `json:"name"`
	PriceOverride *int64  `json:"priceMinor"`
}

// --- wire responses ---

type DishView struct {
	Name       string      `json:"name"`
	Price      money.Money `json:"price"`
	Confidence float64     `json:"confidence"`
	Flags      []string    `json:"flags"`
}

type CategoryView struct {
	Name   string     `json:"name"`
	Dishes []DishView `json:"dishes"`
}

// JobView is the full job as the review screen reads it (status + extracted tree + flags).
type JobView struct {
	ID               string         `json:"id"`
	Status           string         `json:"status"`
	SourceImageRefs  []string       `json:"sourceImageRefs"`
	Extracted        []CategoryView `json:"extracted"`
	PublishedItemIDs []string       `json:"publishedItemIds"`
	FailureReason    string         `json:"failureReason,omitempty"`
	CreatedAt        string         `json:"createdAt"`
	// Pages are the ordered pages (drafts) with each page's read outcome once the job has run.
	Pages     []PageView `json:"pages"`
	MenuName  string     `json:"menuName,omitempty"`
	ExpiresAt string     `json:"expiresAt,omitempty"`
}

// PageView is one page of the job.
type PageView struct {
	Ref     string `json:"ref"`
	Outcome string `json:"outcome,omitempty"`
}

// --- mappers ---

func iso(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func toJobView(d jobDoc, cur money.Currency) JobView {
	cats := make([]CategoryView, 0, len(d.Extracted))
	for _, c := range d.Extracted {
		dishes := make([]DishView, 0, len(c.Dishes))
		for _, dish := range c.Dishes {
			dishes = append(dishes, DishView{
				Name: dish.Name, Price: money.New(dish.PriceMinor, cur),
				Confidence: dish.Confidence, Flags: dish.Flags,
			})
		}
		cats = append(cats, CategoryView{Name: c.Name, Dishes: dishes})
	}
	pages := make([]PageView, 0, len(d.Pages))
	for _, p := range d.Pages {
		pages = append(pages, PageView{Ref: p.Ref, Outcome: p.Outcome})
	}
	if len(pages) == 0 { // a job created the old way (imageRefs) still reports its pages
		for _, ref := range d.SourceImageRefs {
			pages = append(pages, PageView{Ref: ref})
		}
	}
	v := JobView{
		ID: d.ID, Status: d.Status, SourceImageRefs: d.SourceImageRefs, Extracted: cats,
		PublishedItemIDs: d.PublishedItemIDs, FailureReason: d.FailureReason, CreatedAt: iso(d.CreatedAt),
		Pages: pages, MenuName: d.MenuName,
	}
	if d.DraftExpiresAt != nil {
		v.ExpiresAt = iso(*d.DraftExpiresAt)
	}
	return v
}
