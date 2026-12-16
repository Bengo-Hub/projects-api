package tenders

import "github.com/bengobox/projects-service/internal/services/signoff"

// WithSignatures makes every section approval and go/no-go decision keep the signer's signature: a
// fixed private copy in object storage, its key and version next to the decision (the section's
// metadata, the tender's metadata.go_decision).
func (s *Service) WithSignatures(c signoff.Signatures) *Service {
	s.sigs = c
	return s
}
