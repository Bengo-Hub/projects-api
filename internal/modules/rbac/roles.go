package rbac

import (
	"strings"

	"github.com/bengobox/projects-service/internal/rolesync"
)

// System role codes.
const (
	RoleAdmin          = "projects_admin"
	RoleProjectManager = "project_manager"
	RoleMember         = "member"
	RoleViewer         = "viewer"
	// RoleClient is the client portal role (sprint 14): portal only, no staff permissions.
	RoleClient = "client"
)

// RoleDef is a seeded system role.
type RoleDef struct {
	Code        string
	Name        string
	Description string
	Permissions []string
}

// Roles is the seeded system role catalogue, in descending rank (ServiceRole picks the first one a
// user holds).
var Roles = []RoleDef{
	{RoleAdmin, "Projects administrator", "Every project, setting, role and approval", AllCodes()},
	{RoleProjectManager, "Project manager", "Runs the projects they own or belong to: tasks, milestones, team, tenders and QA", []string{
		PermProjectsView, PermProjectsAdd, PermProjectsChange,
		PermTasksManage, PermMilestonesView, PermMilestonesAdd, PermMilestonesChange, PermMilestonesDelete,
		PermMembersView, PermMembersManage, PermCommentsView, PermCommentsAdd, PermCommentsManage,
		PermTendersView, PermTendersAdd, PermTendersChange, PermFinancialsView,
		PermTimeView, PermTimeAdd, PermTimeManage, PermPortalManage, PermQAManage,
		PermBillingManage,
		PermWorkloadView, PermBaselinesView, PermBaselinesAdd, PermBaselinesDelete,
		PermRisksView, PermRisksAdd, PermRisksChange, PermRisksDelete,
		PermChangeRequestsManage, PermChangeApprovals, PermTemplatesView, PermTemplatesAdd, PermAutomationManage,
		PermReportsManage, PermGovernanceManage,
		// AI drafts (sprint 10); the usage log stays with projects_admin.
		PermAIAdd,
	}},
	{RoleMember, "Member", "Works on the projects they belong to: sees every task, edits their own", []string{
		PermProjectsView, PermTasksView, PermTasksAdd, PermTasksChangeOwn,
		PermMilestonesView, PermMembersView, PermCommentsView, PermCommentsAdd, PermCommentsChangeOwn, PermCommentsDeleteOwn,
		PermTendersView, PermTimeViewOwn, PermTimeAdd, PermQARun,
		PermBaselinesView, PermRisksView, PermRisksAdd, PermChangeRequestsView, PermChangeRequestsAdd,
		PermTemplatesView, PermAutomationView, PermReportsView, PermGovernanceView,
		PermAIAdd,
	}},
	{RoleViewer, "Viewer", "Read-only access to the projects they belong to", []string{
		PermProjectsView, PermTasksView, PermMilestonesView, PermMembersView, PermCommentsView, PermTendersView, PermQAView,
		PermBaselinesView, PermRisksView, PermChangeRequestsView, PermReportsView, PermGovernanceView,
	}},
	{RoleClient, "Client", "Client portal only", []string{PermPortalView}},
}

// RoleRank orders role codes by Roles (lower is higher); unknown codes rank last.
func RoleRank(code string) int {
	for i, r := range Roles {
		if r.Code == code {
			return i
		}
	}
	return len(Roles)
}

// SSO role codes: what the projects roles are called in auth-api, where a role code is global
// across every service. member and viewer are core platform roles in auth (member is even a
// customer role there), so the projects versions carry a prefix; MapGlobalRoles maps each back.
const (
	SSORoleAdmin          = RoleAdmin          // projects_admin
	SSORoleProjectManager = RoleProjectManager // project_manager
	SSORoleMember         = "projects_member"
	SSORoleViewer         = "projects_viewer"
	SSORoleClient         = RoleClient // client, a customer role in auth
)

// ssoCodes maps each system role to its SSO code, and ssoNames to its name in auth's role pickers,
// where it sits beside every other service's roles.
var (
	ssoCodes = map[string]string{
		RoleAdmin:          SSORoleAdmin,
		RoleProjectManager: SSORoleProjectManager,
		RoleMember:         SSORoleMember,
		RoleViewer:         SSORoleViewer,
		RoleClient:         SSORoleClient,
	}
	ssoNames = map[string]string{
		RoleAdmin:          "Projects administrator",
		RoleProjectManager: "Project manager",
		RoleMember:         "Projects member",
		RoleViewer:         "Projects viewer",
		RoleClient:         "Projects client",
	}
)

// SSOCatalogue is the role catalogue pushed to auth-api (internal/rolesync): every system role under
// its SSO code, scope projects, with its permission codes; client is flagged customer-facing. Tenant
// custom roles and customised copies stay in projects: auth role codes are global, so a tenant's own
// role cannot live there. The system roles only change with a deploy, so the startup sync keeps auth
// current.
func SSOCatalogue() []rolesync.Role {
	out := make([]rolesync.Role, 0, len(Roles))
	for _, r := range Roles {
		out = append(out, rolesync.Role{
			Code:        ssoCodes[r.Code],
			Name:        ssoNames[r.Code],
			Description: r.Description,
			Scope:       "projects",
			Permissions: append([]string(nil), r.Permissions...),
			Customer:    r.Code == RoleClient,
		})
	}
	return out
}

// MapGlobalRoles maps the global auth-api roles on a token to the default projects role:
// superuser and admin-level roles (and projects_admin) to projects_admin, project_manager to
// project_manager, manager, staff and projects_member to member, projects_viewer to viewer, the
// client portal role (auth-api's projects-portal sign-in) to client, anyone else to viewer. The
// highest ranked role wins, and any staff role wins over client, so a teammate who also signed in to
// a portal keeps their staff access. Explicit assignments made by a projects admin always win over
// this default.
func MapGlobalRoles(global []string) string {
	best := ""
	for _, g := range global {
		code := ""
		switch strings.ToLower(strings.TrimSpace(g)) {
		case "superuser", "super_admin", "admin", "owner", "tenant_admin", "administrator", SSORoleAdmin:
			return RoleAdmin
		case SSORoleProjectManager:
			code = RoleProjectManager
		case "manager", "staff", SSORoleMember:
			code = RoleMember
		case SSORoleViewer:
			code = RoleViewer
		case SSORoleClient:
			code = RoleClient
		}
		if code != "" && (best == "" || RoleRank(code) < RoleRank(best)) {
			best = code
		}
	}
	if best == "" {
		return RoleViewer
	}
	return best
}
