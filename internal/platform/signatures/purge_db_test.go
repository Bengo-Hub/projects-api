package signatures

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/govmodel"
	"github.com/bengobox/projects-service/internal/testutil"
)

// Keys are found wherever an approval sits: inside a tender's decision and its history, and on
// each approver of a logged decision. Another tenant's are not read.
func TestCollectKeysAtAnyDepth(t *testing.T) {
	client, db := testutil.ClientDB(t)
	ctx, tenant, other := context.Background(), uuid.New(), uuid.New()
	p := client.Project.Create().SetTenantID(tenant).SetName("Bridge").SetOwnerID(uuid.New()).SaveX(ctx)
	client.ProjectDecision.Create().SetTenantID(tenant).SetProjectID(p.ID).SetNumber(1).SetTitle("Steel").SetProposedBy(uuid.New()).
		SetApprovals([]govmodel.Approval{{UserID: uuid.New(), SignatureKey: "a"}, {UserID: uuid.New()}}).SaveX(ctx)
	for id, key := range map[uuid.UUID]string{tenant: "b", other: "theirs"} {
		client.Tender.Create().SetTenantID(id).SetTitle("Roads").SetClientName("County").SetNumber("T-" + key).SetCreatedBy(uuid.New()).SetMetadata(map[string]any{
			"go_decision":         map[string]any{MetaKey: key},
			"go_decision_history": []any{map[string]any{MetaKey: key + "-old"}, map[string]any{"decision": "go"}},
		}).SaveX(ctx)
	}
	keys := map[string]bool{}
	for _, col := range []Column{{Table: "project_decisions", Name: "approvals"}, {Table: "tenders", Name: "metadata"}} {
		if err := collectKeys(ctx, db, col, tenant, keys); err != nil {
			t.Fatal(err)
		}
	}
	if len(keys) != 3 || !keys["a"] || !keys["b"] || !keys["b-old"] {
		t.Fatalf("keys = %v, want a, b and b-old", keys)
	}
}
