package tenders

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	entcommittee "github.com/bengobox/projects-service/internal/ent/tendercommittee"
	entseat "github.com/bengobox/projects-service/internal/ent/tendercommitteemember"
	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/services/notify"
)

// Person-addressed tender notices, one event per recipient (notify payload), written in the same
// transaction as the change beside the recipient-free project.tender.* events, which stay as they
// are for other consumers. Each goes only where the recipient is clear, never to the actor:
//
//   - tender.notice.go_decision: the committee members and the tender's owner (its creator);
//   - tender.notice.section_review: the section's reviewer, else the tender's owner;
//   - tender.notice.section_reviewed: the section's assignee;
//   - tender.notice.won and tender.notice.lost: the committee members and the owner;
//   - tender.notice.converted: the committee members and the owner, linking to the new project.
const (
	EventNoticeGoDecision      = "tender.notice.go_decision"
	EventNoticeSectionReview   = "tender.notice.section_review"
	EventNoticeSectionReviewed = "tender.notice.section_reviewed"
	EventNoticeWon             = "tender.notice.won"
	EventNoticeLost            = "tender.notice.lost"
	EventNoticeConverted       = "tender.notice.converted"
)

// orgPath prefixes p with /{org} when ctx carries the slug.
func orgPath(ctx context.Context, p string) string {
	if org := notify.OrgSlug(ctx); org != "" {
		return "/" + org + p
	}
	return p
}

// TenderPath is the team's link to a tender: /{org}/tenders/{id}.
func TenderPath(ctx context.Context, tenderID uuid.UUID) string {
	return orgPath(ctx, "/tenders/"+tenderID.String())
}

// SectionPath is the team's link to a tender section: /{org}/tenders/{id}/sections?section={id}.
func SectionPath(ctx context.Context, tenderID, sectionID uuid.UUID) string {
	return orgPath(ctx, "/tenders/"+tenderID.String()+"/sections?section="+sectionID.String())
}

// ProjectPath is the team's link to a project: /{org}/projects/{id}.
func ProjectPath(ctx context.Context, projectID uuid.UUID) string {
	return orgPath(ctx, "/projects/"+projectID.String())
}

// committeeAndOwner returns the tender's committee members and its owner (creator), in that order
// without repeats.
func committeeAndOwner(ctx context.Context, tx *ent.Tx, t *ent.Tender) ([]uuid.UUID, error) {
	seats, err := tx.TenderCommitteeMember.Query().
		Where(entseat.TenantID(t.TenantID), entseat.HasCommitteeWith(entcommittee.TenderID(t.ID))).
		Select(entseat.FieldUserID).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("load committee: %w", err)
	}
	out := make([]uuid.UUID, 0, len(seats)+1)
	for _, s := range seats {
		out = append(out, s.UserID)
	}
	return append(out, t.CreatedBy), nil
}

// tenderNotice is a notice about tender t by the acting user, linking to path. Extra carries the
// tender's facts (tender_id, tender_number, tender_title, client_name) beside the event's own.
func tenderNotice(ctx context.Context, tx *ent.Tx, t *ent.Tender, path string, extra map[string]any) (notify.Notice, error) {
	actor, err := notify.Actor(ctx, tx, t.TenantID, activity.ActorFrom(ctx))
	if err != nil {
		return notify.Notice{}, err
	}
	all := map[string]any{
		"tender_id": t.ID.String(), "tender_number": t.Number, "tender_title": t.Title, "client_name": t.ClientName,
	}
	for k, v := range extra {
		all[k] = v
	}
	return notify.Notice{TenantID: t.TenantID, AggregateID: t.ID, Actor: actor, ActionPath: path, Extra: all}, nil
}

// noticeTo writes eventType about t to recipients (never the actor).
func noticeTo(ctx context.Context, tx *ent.Tx, eventType string, t *ent.Tender, path string, extra map[string]any, recipients []uuid.UUID) error {
	if len(recipients) == 0 {
		return nil
	}
	n, err := tenderNotice(ctx, tx, t, path, extra)
	if err != nil {
		return err
	}
	return notify.Write(ctx, tx, eventType, n, recipients)
}

// notifyCommittee writes eventType to the committee and the owner.
func notifyCommittee(ctx context.Context, tx *ent.Tx, eventType string, t *ent.Tender, path string, extra map[string]any) error {
	to, err := committeeAndOwner(ctx, tx, t)
	if err != nil {
		return err
	}
	return noticeTo(ctx, tx, eventType, t, path, extra, to)
}

// notifySectionReview tells the section's reviewer, else the tender's owner, that it waits for review.
func notifySectionReview(ctx context.Context, tx *ent.Tx, t *ent.Tender, sec *ent.TenderSection) error {
	to := t.CreatedBy
	if sec.ReviewerID != nil && *sec.ReviewerID != uuid.Nil {
		to = *sec.ReviewerID
	}
	return noticeTo(ctx, tx, EventNoticeSectionReview, t, SectionPath(ctx, t.ID, sec.ID),
		map[string]any{"section_id": sec.ID.String(), "section": sec.Title}, []uuid.UUID{to})
}

// notifySectionReviewed tells the section's assignee the verdict (approved or changes_requested).
func notifySectionReviewed(ctx context.Context, tx *ent.Tx, t *ent.Tender, sec *ent.TenderSection) error {
	if sec.AssigneeID == nil || *sec.AssigneeID == uuid.Nil {
		return nil
	}
	return noticeTo(ctx, tx, EventNoticeSectionReviewed, t, SectionPath(ctx, t.ID, sec.ID), map[string]any{
		"section_id": sec.ID.String(), "section": sec.Title, "decision": sec.Status, "comment_excerpt": excerpt(sec.ReviewComment),
	}, []uuid.UUID{*sec.AssigneeID})
}

// excerptLength is how much of a comment a tender notice carries.
const excerptLength = 200

func excerpt(s string) string {
	r := []rune(s)
	if len(r) > excerptLength {
		return string(r[:excerptLength-3]) + "..."
	}
	return s
}
