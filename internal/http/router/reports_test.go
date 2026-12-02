package router

import (
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"
)

// sprint7Routes are the status report and governance routes, each with a request that stops in the
// handler with a 400 (a malformed id) before any service is touched.
var sprint7Routes = []struct{ method, path string }{
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/status-reports"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/status-reports"},
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID},
	{http.MethodPut, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID},
	{http.MethodDelete, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID + "/refresh"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID + "/publish"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID + "/share"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID + "/unshare"},
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID + "/pdf"},
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/governance/roles"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/governance/roles"},
	{http.MethodPut, "/api/v1/acme/projects/not-a-uuid/governance/roles/" + someID},
	{http.MethodDelete, "/api/v1/acme/projects/not-a-uuid/governance/roles/" + someID},
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/raci"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/raci"},
	{http.MethodPut, "/api/v1/acme/projects/not-a-uuid/raci/" + someID},
	{http.MethodDelete, "/api/v1/acme/projects/not-a-uuid/raci/" + someID},
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/decisions"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/decisions"},
	{http.MethodGet, "/api/v1/acme/projects/not-a-uuid/decisions/" + someID},
	{http.MethodPut, "/api/v1/acme/projects/not-a-uuid/decisions/" + someID},
	{http.MethodDelete, "/api/v1/acme/projects/not-a-uuid/decisions/" + someID},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/decisions/" + someID + "/decide"},
	{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/decisions/" + someID + "/supersede"},
}

// Every sprint 7 team route answers 401 without a token, 403 permission_denied to a portal client,
// 403 feature_not_available without project_management, and reaches the handler for an admin.
func TestSprint7RoutesGate(t *testing.T) {
	h := testRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}}, fakeMembers{})
	hc := testRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}, assigned: map[uuid.UUID]string{uuid.MustParse(testUser): "client"}}, fakeMembers{})
	for _, rt := range sprint7Routes {
		if w := call(h, nil, rt.method, rt.path); w.Code != http.StatusUnauthorized {
			t.Errorf("%s %s without a token: %d", rt.method, rt.path, w.Code)
		}
		if w := call(hc, userClaims("customer"), rt.method, rt.path); w.Code != http.StatusForbidden || bodyOf(t, w.Body.Bytes())["code"] != "permission_denied" {
			t.Errorf("%s %s as a client: %d %s", rt.method, rt.path, w.Code, w.Body.String())
		}
		if w := call(h, userClaims("admin"), rt.method, rt.path); w.Code != http.StatusBadRequest {
			t.Errorf("%s %s as an admin: %d %s, want 400 from the handler", rt.method, rt.path, w.Code, w.Body.String())
		}
		noPlan := userClaims("admin")
		noPlan.SubscriptionFeatures = slices.DeleteFunc(slices.Clone(noPlan.SubscriptionFeatures), func(f string) bool { return f == "project_management" })
		w := call(h, noPlan, rt.method, rt.path)
		if w.Code != http.StatusForbidden || bodyOf(t, w.Body.Bytes())["code"] != "feature_not_available" {
			t.Errorf("%s %s without project_management: %d %s", rt.method, rt.path, w.Code, w.Body.String())
		}
	}
}

// The portal's shared reports need client_portal and projects.portal.view; a teammate without the
// portal code is refused.
func TestPortalReportRoutesGate(t *testing.T) {
	paths := []string{
		"/api/v1/acme/portal/projects/not-a-uuid/status-reports",
		"/api/v1/acme/portal/projects/not-a-uuid/status-reports/" + someID,
		"/api/v1/acme/portal/projects/not-a-uuid/status-reports/" + someID + "/pdf",
	}
	hc := testRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}, assigned: map[uuid.UUID]string{uuid.MustParse(testUser): "client"}}, fakeMembers{})
	hm := testRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}, assigned: map[uuid.UUID]string{uuid.MustParse(testUser): "member"}}, fakeMembers{})
	for _, p := range paths {
		c := userClaims("customer")
		c.SubscriptionFeatures = append(c.SubscriptionFeatures, "client_portal")
		if w := call(hc, c, http.MethodGet, p); w.Code != http.StatusBadRequest {
			t.Errorf("%s as a client: %d %s, want 400 from the handler", p, w.Code, w.Body.String())
		}
		noPortal := userClaims("customer")
		if w := call(hc, noPortal, http.MethodGet, p); w.Code != http.StatusForbidden || bodyOf(t, w.Body.Bytes())["code"] != "feature_not_available" {
			t.Errorf("%s without client_portal: %d %s", p, w.Code, w.Body.String())
		}
		m := userClaims("staff")
		m.SubscriptionFeatures = append(m.SubscriptionFeatures, "client_portal")
		if w := call(hm, m, http.MethodGet, p); w.Code != http.StatusForbidden || bodyOf(t, w.Body.Bytes())["code"] != "permission_denied" {
			t.Errorf("%s as a member: %d %s", p, w.Code, w.Body.String())
		}
	}
}

// Sharing needs projects.portal.manage beside reports.manage, and the digest switch the admin tier:
// a member (reports.view only) is refused both.
func TestShareAndDigestNeedMore(t *testing.T) {
	hm := testRouter(t, &fakeRBAC{roles: map[uuid.UUID]string{}, assigned: map[uuid.UUID]string{uuid.MustParse(testUser): "member"}}, fakeMembers{})
	m := userClaims("staff")
	for _, rt := range []struct{ method, path string }{
		{http.MethodPost, "/api/v1/acme/projects/not-a-uuid/status-reports/" + someID + "/share"},
		{http.MethodPut, "/api/v1/acme/settings/digest"},
	} {
		if w := call(hm, m, rt.method, rt.path); w.Code != http.StatusForbidden {
			t.Errorf("%s %s as a member: %d %s", rt.method, rt.path, w.Code, w.Body.String())
		}
	}
	// A member reads the switch; with no digest service wired the handler answers 503.
	if w := call(hm, m, http.MethodGet, "/api/v1/acme/settings/digest"); w.Code != http.StatusServiceUnavailable {
		t.Errorf("GET digest as a member: %d %s", w.Code, w.Body.String())
	}
}
