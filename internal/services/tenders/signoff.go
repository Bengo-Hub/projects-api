package tenders

import (
	"context"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/platform/signatures"
)

// SignatureCapturer keeps a fixed private copy of an approver's saved signature at sign-off and
// answers the image to print for an approval
// (platform/signatures.Service, valid as a nil pointer). An empty Copy means none: the approval
// goes ahead unsigned.
type SignatureCapturer interface {
	Capture(ctx context.Context, tenantID, userID uuid.UUID) signatures.Copy
	ForRecord(ctx context.Context, tenantID, userID uuid.UUID, c signatures.Copy) []byte
}

// WithSignatures makes every section approval keep the reviewer's signature: a fixed private copy
// in object storage, its key and version in the section's metadata next to reviewed_by.
func (s *Service) WithSignatures(c SignatureCapturer) *Service {
	s.sigs = c
	return s
}

// captureSignature is the reviewer's signature copy for an approval, or an empty Copy (changes
// requested, no capturer, no user, none saved). Called before the review transaction opens, so
// auth-api latency never holds the tender lock.
func (s *Service) captureSignature(ctx context.Context, tenantID, userID uuid.UUID, approve bool) signatures.Copy {
	if !approve || s.sigs == nil || userID == uuid.Nil {
		return signatures.Copy{}
	}
	return s.sigs.Capture(ctx, tenantID, userID)
}
