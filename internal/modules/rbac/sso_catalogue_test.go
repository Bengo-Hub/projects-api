package rbac

import (
	"testing"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/rolesync"
)

// Every system role is pushed under an SSO code that maps straight back to it, with its permissions,
// scope projects; only client is customer-facing, and no generic core code (member, viewer) is used.
func TestSSOCatalogueRoundTrips(t *testing.T) {
	cat := SSOCatalogue()
	if len(cat) != len(Roles) {
		t.Fatalf("%d roles pushed, %d system roles", len(cat), len(Roles))
	}
	for i, r := range cat {
		local := Roles[i]
		if r.Code == "" || r.Code == "member" || r.Code == "viewer" || r.Name == "" || r.Scope != "projects" {
			t.Errorf("pushed role %+v", r)
		}
		if len(r.Permissions) != len(local.Permissions) {
			t.Errorf("%s: %d permissions pushed, %d held", r.Code, len(r.Permissions), len(local.Permissions))
		}
		if r.Customer != (local.Code == RoleClient) {
			t.Errorf("%s customer = %v", r.Code, r.Customer)
		}
		if got := MapGlobalRoles([]string{r.Code}); got != local.Code {
			t.Errorf("SSO %s maps to %s, want %s", r.Code, got, local.Code)
		}
	}
	if _, err := rolesync.Payload("projects", cat); err != nil {
		t.Fatal(err)
	}
}

// The highest ranked SSO role wins; a staff role beats client.
func TestMapGlobalRolesSSOCodes(t *testing.T) {
	for _, c := range []struct {
		roles []string
		want  string
	}{
		{[]string{SSORoleViewer, SSORoleProjectManager}, RoleProjectManager},
		{[]string{SSORoleMember, "manager"}, RoleMember},
		{[]string{SSORoleClient, SSORoleViewer}, RoleViewer},
		{[]string{SSORoleProjectManager, SSORoleAdmin}, RoleAdmin},
		{[]string{"cashier", SSORoleMember}, RoleMember},
	} {
		if got := MapGlobalRoles(c.roles); got != c.want {
			t.Errorf("%v -> %s, want %s", c.roles, got, c.want)
		}
	}
}

func TestUnusedOfKeepsOnlyUnheldTenantRoles(t *testing.T) {
	held, free, copyFree, system := uuid.New(), uuid.New(), uuid.New(), uuid.New()
	views := []RoleView{
		{ID: system, Code: RoleViewer, System: true, Scope: "global"},
		{ID: held, Code: "qa_lead", Scope: "tenant", Holders: 2},
		{ID: free, Code: "estimator", Scope: "tenant", Holders: 0},
		{ID: copyFree, Code: RoleMember, Scope: "tenant", IsCustomized: true, Holders: 0},
	}
	got := unusedOf(views, map[uuid.UUID]bool{held: true})
	if len(got) != 2 || got[0].ID != free || got[1].ID != copyFree {
		t.Fatalf("unused = %+v", got)
	}
}
