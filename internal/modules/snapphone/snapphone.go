// Package snapphone is the AI-Snap "Snap with your phone" handoff (C-05): the owner shows a QR code, the
// phone opens it (no login — the link IS the credential, scoped to one business, 10 minutes, one purpose),
// takes photos, and they appear on the owner's screen. State lives in Redis with a TTL; nothing is stored in
// Postgres. Photos go straight to object storage via the normal presign (kind "aisnap").
package snapphone

import (
	"servd/backend/internal/cosmos"
	"servd/backend/internal/cosmos/catalogue"
	"context"
	"crypto/rand"
	"encoding/base32"
	"net/http"
	"strings"
	"time"

	"servd/backend/internal/modules/upload"
	"servd/backend/internal/platform/codes"
	"servd/backend/internal/platform/httpx"
	"servd/backend/internal/platform/messages"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	goredis "github.com/redis/go-redis/v9"
)

const (
	sessionTTL = 10 * time.Minute
	maxPhotos  = 10
)

var (
	CodeSessionCreated = codes.New("SV-SNAP-OK-0101", "snapphone.created", codes.SevOK, http.StatusCreated)
	CodeSessionView    = codes.New("SV-SNAP-OK-0102", "snapphone.view", codes.SevOK, http.StatusOK)
	CodePresigned      = codes.New("SV-SNAP-OK-0103", "snapphone.presigned", codes.SevOK, http.StatusOK)
	CodePhotoAdded     = codes.New("SV-SNAP-OK-0104", "snapphone.photo_added", codes.SevOK, http.StatusOK)
	CodeExpired        = codes.New("SV-SNAP-ERR-0101", "snapphone.expired", codes.SevNotFound, http.StatusNotFound)
	CodeBadPhoto       = codes.New("SV-SNAP-ERR-0102", "snapphone.bad_photo", codes.SevBodyValidation, http.StatusUnprocessableEntity)
	CodeTooMany        = codes.New("SV-SNAP-ERR-0103", "snapphone.too_many", codes.SevConflict, http.StatusConflict)
)

func init() {
	for k, v := range map[string]string{
		"snapphone.created":     "Phone link ready.",
		"snapphone.view":        "Phone session.",
		"snapphone.presigned":   "Upload target ready.",
		"snapphone.photo_added": "Photo added.",
		"snapphone.expired":     "This link has expired. Scan a fresh code on your computer.",
		"snapphone.bad_photo":   "That photo couldn’t be added.",
		"snapphone.too_many":    "You can add up to 10 photos.",
	} {
		messages.Register(messages.DefaultLocale, k, v)
	}
}

// Presigner is the upload module's presign operation.
type Presigner interface {
	Presign(ctx context.Context, businessScope string, req upload.PresignReq) httpx.ServiceResult[upload.PresignView]
}

type PrincipalFunc func(c *gin.Context) (businessID, branchScope, userID string, ok bool)

// DraftAttacher appends a photo to the owner's AI-Snap draft (aisnap.Module.Drafts()). Optional: without it (or without
// a draft on the session) photos live only in the session's Redis list, as before.
type DraftAttacher interface {
	AttachPhoto(ctx context.Context, businessID uuid.UUID, draftID, ref string) error
}

type Deps struct {
	// Drafts, when set, makes a phone photo land IN the owner's draft job so the desktop and the phone share one page list.
	Drafts       DraftAttacher
	Redis        *goredis.Client
	Presigner    Presigner
	RU           *httpx.ResponseUtil
	Principal    PrincipalFunc
	Auth         gin.HandlerFunc
	RequireOwner gin.HandlerFunc
	// PhoneBaseURL is where the phone page lives (the owner app origin); the QR encodes PhoneBaseURL + "/snap/<token>".
	PhoneBaseURL string
}

type Module struct{ d Deps }

func New(d Deps) *Module { return &Module{d: d} }

func (m *Module) Init() error {
	return messages.MustHave("snapphone.created", "snapphone.view", "snapphone.presigned", "snapphone.photo_added", "snapphone.expired", "snapphone.bad_photo", "snapphone.too_many")
}

func newToken() string {
	b := make([]byte, 15)
	_, _ = rand.Read(b)
	return strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(b))
}

func key(token, part string) string { return "snapphone:" + token + ":" + part }

type sessionView struct {
	Token     string   `json:"token"`
	URL       string   `json:"url"`
	ExpiresIn int      `json:"expiresIn"`
	Photos    []string `json:"photos"`
	Connected bool     `json:"connected"`
}

// Register mounts: owner create/poll, and the public phone routes (guarded by the caller's rate limiter).
func (m *Module) Register(r *gin.RouterGroup, publicMW ...gin.HandlerFunc) {
	owner := r.Group("/owner/aisnap/phone-sessions")
	owner.Use(m.d.Auth, m.d.RequireOwner)
	owner.POST("", cosmos.Require(catalogue.PermAisnapPhoneCreateSession), m.create)
	owner.GET("/:token", cosmos.Require(catalogue.PermAisnapPhoneCreateSession), m.view)

	pub := r.Group("/snap/phone/:token", publicMW...)
	pub.GET("", cosmos.Capability("phone-token"), m.phoneHello)
	pub.POST("/presign", cosmos.Capability("phone-token"), m.phonePresign)
	pub.POST("/photos", cosmos.Capability("phone-token"), m.phoneAddPhoto)
}

func (m *Module) create(c *gin.Context) {
	biz, _, user, ok := m.d.Principal(c)
	if !ok {
		m.d.RU.FailCode(c, codes.Unauthorized)
		return
	}
	token := newToken()
	ctx := c.Request.Context()
	// An optional draft id ties the session to the owner's AI-Snap draft (body {"draftId": "..."}).
	var body struct {
		DraftID string `json:"draftId"`
	}
	_ = c.ShouldBindJSON(&body)
	if err := m.d.Redis.HSet(ctx, key(token, "s"), "biz", biz, "user", user, "connected", "0", "draft", strings.TrimSpace(body.DraftID)).Err(); err != nil {
		m.d.RU.Fail(c, httpx.NewFailure(codes.ServerFault).WithDiagnostic(err.Error()))
		return
	}
	m.d.Redis.Expire(ctx, key(token, "s"), sessionTTL)
	url := strings.TrimRight(m.d.PhoneBaseURL, "/") + "/snap/" + token
	httpx.Result(m.d.RU, c, httpx.Ok(sessionView{Token: token, URL: url, ExpiresIn: int(sessionTTL.Seconds()), Photos: []string{}}, CodeSessionCreated))
}

// session loads a live session's business id, or reports it expired.
func (m *Module) session(c *gin.Context, token string) (string, bool) {
	biz, err := m.d.Redis.HGet(c.Request.Context(), key(token, "s"), "biz").Result()
	if err != nil || biz == "" {
		m.d.RU.Fail(c, httpx.NewFailure(CodeExpired))
		return "", false
	}
	return biz, true
}

func (m *Module) view(c *gin.Context) {
	token := c.Param("token")
	biz, ok := m.session(c, token)
	if !ok {
		return
	}
	ownerBiz, _, _, authed := m.d.Principal(c)
	if !authed || ownerBiz != biz {
		m.d.RU.FailCode(c, codes.Forbidden)
		return
	}
	ctx := c.Request.Context()
	photos, _ := m.d.Redis.LRange(ctx, key(token, "photos"), 0, -1).Result()
	conn, _ := m.d.Redis.HGet(ctx, key(token, "s"), "connected").Result()
	ttl, _ := m.d.Redis.TTL(ctx, key(token, "s")).Result()
	if photos == nil {
		photos = []string{}
	}
	httpx.Result(m.d.RU, c, httpx.Ok(sessionView{Token: token, ExpiresIn: int(ttl.Seconds()), Photos: photos, Connected: conn == "1"}, CodeSessionView))
}

// phoneHello marks the session connected (the phone opened the link) and reports how many photos it has.
func (m *Module) phoneHello(c *gin.Context) {
	token := c.Param("token")
	if _, ok := m.session(c, token); !ok {
		return
	}
	ctx := c.Request.Context()
	m.d.Redis.HSet(ctx, key(token, "s"), "connected", "1")
	n, _ := m.d.Redis.LLen(ctx, key(token, "photos")).Result()
	httpx.Result(m.d.RU, c, httpx.Ok(map[string]any{"photos": n, "max": maxPhotos}, CodeSessionView))
}

func (m *Module) phonePresign(c *gin.Context) {
	token := c.Param("token")
	biz, ok := m.session(c, token)
	if !ok {
		return
	}
	var in struct {
		ContentType string `json:"contentType"`
		Filename    string `json:"filename"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		m.d.RU.Fail(c, httpx.NewFailure(codes.ReqMalformed).WithDiagnostic(err.Error()))
		return
	}
	res := m.d.Presigner.Presign(c.Request.Context(), biz, upload.PresignReq{Kind: "aisnap", ContentType: in.ContentType, Filename: in.Filename})
	if !res.IsOk() {
		httpx.Result(m.d.RU, c, res)
		return
	}
	// Only a URL we just minted may be registered as a photo — the phone can't inject arbitrary links.
	ctx := c.Request.Context()
	m.d.Redis.SAdd(ctx, key(token, "allowed"), res.Value().PublicURL)
	m.d.Redis.Expire(ctx, key(token, "allowed"), sessionTTL)
	httpx.Result(m.d.RU, c, httpx.Ok(res.Value(), CodePresigned))
}

func (m *Module) phoneAddPhoto(c *gin.Context) {
	token := c.Param("token")
	if _, ok := m.session(c, token); !ok {
		return
	}
	var in struct {
		URL string `json:"url"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		m.d.RU.Fail(c, httpx.NewFailure(codes.ReqMalformed).WithDiagnostic(err.Error()))
		return
	}
	ctx := c.Request.Context()
	if allowed, _ := m.d.Redis.SIsMember(ctx, key(token, "allowed"), in.URL).Result(); !allowed {
		m.d.RU.Fail(c, httpx.NewFailure(CodeBadPhoto))
		return
	}
	if n, _ := m.d.Redis.LLen(ctx, key(token, "photos")).Result(); n >= maxPhotos {
		m.d.RU.Fail(c, httpx.NewFailure(CodeTooMany))
		return
	}
	m.d.Redis.SRem(ctx, key(token, "allowed"), in.URL)
	// Into the owner's draft too (best-effort: the Redis list below still reports the photo if the draft is gone).
	if m.d.Drafts != nil {
		draft, _ := m.d.Redis.HGet(ctx, key(token, "s"), "draft").Result()
		biz, _ := m.d.Redis.HGet(ctx, key(token, "s"), "biz").Result()
		if bid, err := uuid.Parse(biz); err == nil && draft != "" {
			_ = m.d.Drafts.AttachPhoto(ctx, bid, draft, in.URL)
		}
	}
	m.d.Redis.RPush(ctx, key(token, "photos"), in.URL)
	m.d.Redis.Expire(ctx, key(token, "photos"), sessionTTL)
	httpx.Result(m.d.RU, c, httpx.Ok(map[string]string{"url": in.URL}, CodePhotoAdded))
}
