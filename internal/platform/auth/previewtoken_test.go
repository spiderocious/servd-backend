package auth

import (
	"testing"
	"time"

	"github.com/google/uuid"
)

func TestPreviewTokenRoundTripAndTamper(t *testing.T) {
	biz, grp := uuid.New(), uuid.New()
	now := time.Now()
	tok := SignPreview("s3cret", PreviewClaims{BusinessID: biz, GroupID: &grp}, now.Add(time.Hour))
	c, err := ParsePreview("s3cret", tok, now)
	if err != nil || c.BusinessID != biz || c.GroupID == nil || *c.GroupID != grp {
		t.Fatalf("round trip failed: %+v %v", c, err)
	}
	if _, err := ParsePreview("other", tok, now); err == nil {
		t.Error("wrong secret must fail")
	}
	if _, err := ParsePreview("s3cret", tok, now.Add(2*time.Hour)); err == nil {
		t.Error("expired must fail")
	}
	if _, err := ParsePreview("s3cret", "pv1.eyJiIjoieCJ9.AAAA", now); err == nil {
		t.Error("forged payload must fail")
	}
}
