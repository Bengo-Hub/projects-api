package tenders

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/services/notify"
)

// Each tender notice goes only to its clear recipients, never the actor, with a link into the
// tender: the section reviewer and assignee, the committee and the owner.
func TestTenderNotices(t *testing.T) {
	f := newTFx(t)
	ctx := context.Background()
	slug := func(u uuid.UUID) context.Context { return notify.WithOrgSlug(activity.WithActor(ctx, u), "acme") }
	committee := f.client.TenderCommittee.Create().SetTenantID(f.tenant).SetTenderID(f.tender.ID).SetName("Bid committee").SaveX(ctx)
	f.client.TenderCommitteeMember.Create().SetTenantID(f.tenant).SetCommitteeID(committee.ID).SetUserID(f.ben).SaveX(ctx)

	title := "Technical proposal"
	ana, ben := f.ana.String(), f.ben.String()
	sec, err := f.svc.CreateSection(f.asLead, f.tenant, f.tender.ID, SectionInput{Title: &title, AssigneeID: &ana, ReviewerID: &ben})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.svc.SubmitSection(slug(f.ana), f.tenant, f.tender.ID, sec.ID, false); err != nil {
		t.Fatal(err)
	}
	link := "/acme/tenders/" + f.tender.ID.String() + "/sections?section=" + sec.ID.String()
	rev := f.events(t, EventNoticeSectionReview)
	if len(rev) != 1 || rev[0]["recipient_user_id"] != ben || rev[0]["action_path"] != link || rev[0]["section"] != title ||
		rev[0]["tender_number"] != f.tender.Number {
		t.Fatalf("review notice %v", rev)
	}
	if _, err := f.svc.ReviewSection(slug(f.ben), f.tenant, f.tender.ID, sec.ID, false, "Add the method statement", false); err != nil {
		t.Fatal(err)
	}
	done := f.events(t, EventNoticeSectionReviewed)
	if len(done) != 1 || done[0]["recipient_user_id"] != ana || done[0]["decision"] != SectionChangesRequested ||
		done[0]["comment_excerpt"] != "Add the method statement" {
		t.Fatalf("reviewed notice %v", done)
	}

	// The decision by the owner reaches the committee only (the owner acted).
	if _, err := f.svc.Decide(slug(f.lead), f.tenant, f.tender.ID, DecisionInput{Criteria: f.evalCriteria, Decision: DecisionGo}); err != nil {
		t.Fatal(err)
	}
	gd := f.events(t, EventNoticeGoDecision)
	if len(gd) != 1 || gd[0]["recipient_user_id"] != ben || gd[0]["decision"] != DecisionGo ||
		gd[0]["action_path"] != "/acme/tenders/"+f.tender.ID.String() || gd[0]["project_id"] != "" {
		t.Fatalf("decision notice %v", gd)
	}
}
