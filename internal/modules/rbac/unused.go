package rbac

import (
	"context"

	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/ent"
	entassign "github.com/bengobox/projects-service/internal/ent/userroleassignment"
)

// UnusedRoles is a read-only clean-up report: the tenant's own roles (custom roles and customised
// copies of the default roles) that nobody in the tenant holds, meaning no assignment that has not
// ended, whatever the person's status. The seeded default roles are never listed. Nothing is
// deleted; a projects admin removes a role through DELETE /rbac/roles/{id} after reviewing it.
func (s *Service) UnusedRoles(ctx context.Context, tenantID uuid.UUID) ([]RoleView, error) {
	views, err := s.ListRoles(ctx, tenantID)
	if err != nil {
		return nil, err
	}
	var counts []struct {
		RoleID uuid.UUID `json:"role_id"`
		Count  int       `json:"count"`
	}
	if err := s.client.UserRoleAssignment.Query().Where(entassign.TenantID(tenantID), notEnded()).
		GroupBy(entassign.FieldRoleID).Aggregate(ent.Count()).Scan(ctx, &counts); err != nil {
		return nil, err
	}
	held := make(map[uuid.UUID]bool, len(counts))
	for _, c := range counts {
		if c.Count > 0 {
			held[c.RoleID] = true
		}
	}
	return unusedOf(views, held), nil
}

// unusedOf keeps the tenant-owned, non-system roles not in held, with Holders zero.
func unusedOf(views []RoleView, held map[uuid.UUID]bool) []RoleView {
	out := []RoleView{}
	for _, v := range views {
		if v.System || v.Scope != "tenant" || held[v.ID] {
			continue
		}
		v.Holders = 0
		out = append(out, v)
	}
	return out
}
