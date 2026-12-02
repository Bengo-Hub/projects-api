package router

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
	"go.uber.org/zap"

	handlers "github.com/bengobox/projects-service/internal/http/handlers"
	"github.com/bengobox/projects-service/internal/modules/rbac"
)

// sprint10Routes are the AI routes, each with a request that stops in the handler with a 400
// before any service is touched (a malformed id, a missing body or a bad query).
var sprint10Routes = []struct{ method, path string }{
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/ai/task-breakdown"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/ai/status-summary"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/ai/risk-suggestions"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/ai/estimates"},
	{http.MethodPost, "/api/v1/acme/ai/search"},
	{http.MethodGet, "/api/v1/acme/ai/usage?days=x"},
}

func aiRouter(t *testing.T, r *fakeRBAC, members fakeMembers) http.Handler {
	t.Helper()
	d := testDeps(t, r, members)
	d.Handlers.AI = handlers.NewAIHandler(zap.NewNop(), nil, nil)
	return New(d)
}

// Every AI route answers 401 without a token, 403 to a portal client, and lets a projects admin
// through to the handler.
func TestAIRoutesGate(t *testing.T) {
	h := aiRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}}, fakeMembers{})
	hc := aiRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}, assigned: map[uuid.UUID]string{uuid.MustParse(testUser): "client"}}, fakeMembers{})
	for _, rt := range sprint10Routes {
		if w := call(h, nil, rt.method, rt.path); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d", rt.method, rt.path, w.Code)
		}
		if w := call(hc, userClaims("customer"), rt.method, rt.path); w.Code != http.StatusForbidden || bodyOf(t, w.Body.Bytes())["code"] != "permission_denied" {
			t.Errorf("%s %s as a client: %d %s", rt.method, rt.path, w.Code, w.Body.String())
		}
		if w := call(h, userClaims("admin"), rt.method, rt.path); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s as an admin: %d %s, want 400 from the handler", rt.method, rt.path, w.Code, w.Body.String())
		}
	}
}

// Without project_management the AI routes answer 403 feature_not_available with upgrade.
func TestAIModuleGate(t *testing.T) {
	h := aiRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}}, fakeMembers{})
	for _, rt := range sprint10Routes {
		c := userClaims("admin")
		c.SubscriptionFeatures = slices.DeleteFunc(slices.Clone(c.SubscriptionFeatures), func(f string) bool { return f == "project_management" })
		w := call(h, c, rt.method, rt.path)
		b := bodyOf(t, w.Body.Bytes())
		// A read refused by the module gate, a mutation by the layer 2 subscription gate: both
		// name project_management and carry upgrade.
		if w.Code != http.StatusForbidden || b["required_feature"] != "project_management" || b["upgrade"] != true {
			t.Errorf("%s %s without project_management: %d %v", rt.method, rt.path, w.Code, b)
		}
	}
}

// A member may ask for drafts on their own projects only, and never reads the usage log; a viewer
// (no projects.ai.add) is refused every paid route.
func TestAIMembershipAndRoles(t *testing.T) {
	mine := uuid.MustParse(someID)
	h := aiRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}}, fakeMembers{mine: true})
	staff := userClaims("staff")
	other := uuid.New().String()
	for _, p := range []string{"/ai/task-breakdown", "/ai/status-summary", "/ai/risk-suggestions", "/ai/estimates"} {
		if w := call(h, staff, http.MethodPost, "/api/v1/acme/projects/"+other+p); w.Code != http.StatusNotFound {
			t.Errorf("a member %s on another project: %d, want 404", p, w.Code)
		}
	}
	if w := call(h, staff, http.MethodGet, "/api/v1/acme/ai/usage"); w.Code != http.StatusForbidden {
		t.Errorf("a member reading the usage log: %d, want 403", w.Code)
	}
	// Past the gates a member's own project reaches the handler (no body: 400).
	if w := call(h, staff, http.MethodPost, "/api/v1/acme/projects/"+someID+"/ai/task-breakdown"); w.Code != http.StatusBadRequest {
		t.Errorf("a member on their project: %d, want 400", w.Code)
	}

	viewer := aiRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}, assigned: map[uuid.UUID]string{uuid.MustParse(testUser): rbac.RoleViewer}}, fakeMembers{mine: true})
	for _, rt := range sprint10Routes {
		if w := call(viewer, userClaims("staff"), rt.method, rt.path); w.Code != http.StatusForbidden {
			t.Errorf("a viewer %s %s: %d, want 403", rt.method, rt.path, w.Code)
		}
	}
}
