package qa

import (
	"context"
	"fmt"
	"time"

	"github.com/Bengo-Hub/reports"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	"github.com/bengobox/projects-service/internal/platform/signatures"
	"github.com/bengobox/projects-service/internal/qamodel"
	"github.com/bengobox/projects-service/internal/services/people"
	"github.com/bengobox/projects-service/internal/services/signoff"
)

// WithSignatures makes an acceptance keep the signature of whoever accepted the session: a fixed
// private copy in object storage, its key and version in metadata.decision.
func (s *Service) WithSignatures(sigs signoff.Signatures) *Service { s.sigs = sigs; return s }

// decisionDoc is what the decision page shows. The acceptance report itself is frozen at close and
// its SHA-256 recorded, so the decision made afterwards gets its own page, which quotes that hash.
type decisionDoc struct {
	session     *ent.QASession
	reason      string
	at          time.Time
	deciderName string
	signature   []byte
}

// DecisionPDF renders the decision on a session as a one-page PDF with its SHA-256. A session that
// is not accepted or rejected yet is a conflict.
func (s *Service) DecisionPDF(ctx context.Context, tenantID, id uuid.UUID) ([]byte, string, error) {
	sess, err := s.GetSession(ctx, tenantID, id)
	if err != nil {
		return nil, "", err
	}
	raw, ok := sess.Metadata["decision"].(map[string]any)
	if !ok || (sess.Status != qamodel.SessionAccepted && sess.Status != qamodel.SessionRejected) {
		return nil, "", conflict("this session has not been accepted or rejected yet")
	}
	doc := decisionDoc{session: sess, reason: metaString(raw, "reason")}
	doc.at, _ = time.Parse(time.RFC3339, metaString(raw, "at"))
	// A session decided before the decider was recorded prints a blank name and line.
	if by, err := uuid.Parse(metaString(raw, "decided_by")); err == nil {
		names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, []uuid.UUID{by})
		if err != nil {
			return nil, "", err
		}
		doc.deciderName = names[by].Label()
		if sess.Status == qamodel.SessionAccepted {
			doc.signature = signoff.Image(ctx, s.sigs, tenantID, by, signatures.FromMetadata(raw))
		}
	}
	return signoff.Render(buildDecision(doc), "qa decision")
}

func buildDecision(d decisionDoc) *reports.Report {
	sess := d.session
	tenant := metaString(sess.Metadata, "tenant_name")
	if tenant == "" {
		tenant = metaString(sess.Metadata, "tenant_slug")
	}
	subject := sess.SubjectKind
	if sess.SubjectRef != "" {
		subject += ": " + sess.SubjectRef
	}
	pairs := []reports.KV{{Label: "Decision", Value: signoff.Label(sess.Status), Bold: true}}
	if d.deciderName != "" {
		pairs = append(pairs, reports.KV{Label: "Decided by", Value: d.deciderName})
	}
	if !d.at.IsZero() {
		pairs = append(pairs, reports.KV{Label: "Decided on", Value: reports.Date(d.at)})
	}
	if data, ok := frozenReport(sess); ok {
		verdict := "Not met"
		if data.Outcome.Accepted {
			verdict = "Met"
		}
		pairs = append(pairs,
			reports.KV{Label: "Pass rule", Value: verdict},
			reports.KV{Label: "Weighted score", Value: fmt.Sprintf("%.1f%%", data.Outcome.Score)},
			reports.KV{Label: "Session closed on", Value: reports.Date(data.ClosedAt)})
	}
	r := &reports.Report{
		Title:       "Acceptance decision",
		Subtitle:    sess.Title,
		TenantName:  tenant,
		GeneratedAt: time.Now().UTC(),
		Meta:        [][2]string{{"Subject", subject}, {"Decision", signoff.Label(sess.Status)}},
		Footer:      "QA session " + sess.ID.String(),
		Sections:    []reports.Section{{Kind: reports.SectionKeyValue, Title: "Decision", Pairs: pairs}},
	}
	if paras := signoff.Paragraphs(d.reason); len(paras) > 0 {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Reason", Paragraphs: paras})
	}
	if sess.DocumentHash != "" {
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionProse, Title: "Acceptance report", Paragraphs: []string{
			"This decision is about the acceptance report of this session with the SHA-256 fingerprint below.", sess.DocumentHash}})
	}
	if sess.Status == qamodel.SessionAccepted {
		line := reports.Signature{Role: "Accepted by", Name: d.deciderName, DateLabel: "Date", Image: d.signature}
		if !d.at.IsZero() {
			line.Note = "Accepted in the app on " + reports.Date(d.at)
		}
		r.Sections = append(r.Sections, reports.Section{Kind: reports.SectionSignature, Title: "Sign-off", Signatures: []reports.Signature{line}})
	}
	return r
}
