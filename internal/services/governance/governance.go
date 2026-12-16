// Package governance holds a project's governance (sprint 7, US-7.1): the governance roles (who
// sponsors and steers the project), the RACI matrix (who is responsible, accountable, consulted and
// informed for each activity) and the decision log (what was decided, why, and who approved it).
//
// Every write records its activity entry and its project.* outbox event in the same transaction.
package governance

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/Bengo-Hub/httpware/richtext"
	"github.com/google/uuid"
	"go.uber.org/zap"

	"github.com/bengobox/projects-service/internal/ent"
	entproject "github.com/bengobox/projects-service/internal/ent/project"
	entdecision "github.com/bengobox/projects-service/internal/ent/projectdecision"
	entrole "github.com/bengobox/projects-service/internal/ent/projectgovernancerole"
	entraci "github.com/bengobox/projects-service/internal/ent/projectracientry"
	enttask "github.com/bengobox/projects-service/internal/ent/task"
	"github.com/bengobox/projects-service/internal/govmodel"
	"github.com/bengobox/projects-service/internal/platform/events"
	"github.com/bengobox/projects-service/internal/services/activity"
	"github.com/bengobox/projects-service/internal/services/notify"
	"github.com/bengobox/projects-service/internal/services/people"
	"github.com/bengobox/projects-service/internal/services/signoff"
	"github.com/bengobox/projects-service/internal/services/txn"
)

var (
	// ErrNotFound is a project, role, RACI row or decision the tenant does not have.
	ErrNotFound = errors.New("not found")
	// ErrNotApprover refuses a verdict from someone the decision does not name as an approver.
	ErrNotApprover = errors.New("only an approver named on this decision can decide it")
)

// ValidationError is a 422 with a message the user can act on.
type ValidationError string

func (e ValidationError) Error() string { return string(e) }

// StateError is a 409: the record is not in a state that allows the action.
type StateError struct {
	Code string
	Msg  string
}

func (e *StateError) Error() string { return e.Msg }

// Governance roles a seat may hold.
var RoleKinds = []string{"sponsor", "steering_committee", "project_board", "project_manager", "quality_assurance", "stakeholder", "other"}

// Decision states and impacts.
const (
	DecisionProposed   = "proposed"
	DecisionApproved   = "approved"
	DecisionRejected   = "rejected"
	DecisionSuperseded = "superseded"
)

var decisionImpacts = []string{"", "scope", "schedule", "cost", "quality", "other"}

// Events (subject project.<type>); none is person-addressed.
const (
	EventRoleChanged     = "governance.role_changed"
	EventRACIChanged     = "governance.raci_changed"
	EventDecisionLogged  = "decision.logged"
	EventDecisionDecided = "decision.decided"
)

// Limits.
const (
	MaxRoles        = 200
	MaxRACIRows     = 500
	MaxRACIPeople   = 50
	MaxDecisions    = 5000
	MaxApprovers    = 20
	MaxTextRunes    = 20000
	MaxNameRunes    = 200
	MaxCommentRunes = 2000
)

// Service is the governance service.
type Service struct {
	client *ent.Client
	log    *zap.Logger
	sigs   signoff.Signatures // WithSignatures; nil: approvals are unsigned
}

// NewService builds the service.
func NewService(client *ent.Client, log *zap.Logger) *Service {
	return &Service{client: client, log: log.Named("governance.svc")}
}

func clean(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	if r := []rune(s); len(r) > max {
		s = strings.TrimSpace(string(r[:max]))
	}
	return s
}

func richField(name, v string) (string, error) {
	out := richtext.Sanitize(v)
	if len([]rune(out)) > MaxTextRunes {
		return "", ValidationError(fmt.Sprintf("%s is at most %d characters", name, MaxTextRunes))
	}
	return out, nil
}

func checkProject(ctx context.Context, tx *ent.Tx, tenantID, projectID uuid.UUID) error {
	ok, err := tx.Project.Query().Where(entproject.ID(projectID), entproject.TenantID(tenantID)).Exist(ctx)
	if err != nil {
		return fmt.Errorf("load project: %w", err)
	}
	if !ok {
		return ErrNotFound
	}
	return nil
}

func record(ctx context.Context, tx *ent.Tx, tenantID, projectID uuid.UUID, entity string, id uuid.UUID, action string, changes map[string]any) error {
	return activity.Record(ctx, tx, activity.Entry{
		TenantID: tenantID, ProjectID: activity.Ref(projectID), EntityType: entity, EntityID: id, Action: action, Changes: changes,
	})
}

// staff checks that every id is on the project's team (owner or active non-client member).
func staff(ctx context.Context, tx *ent.Tx, tenantID, projectID uuid.UUID, ids []uuid.UUID, what string) error {
	if len(ids) == 0 {
		return nil
	}
	members, err := notify.Members(ctx, tx, tenantID, projectID, ids)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if !members[id] {
			return ValidationError(what + " must be on the project's team")
		}
	}
	return nil
}

func dedupe(ids []uuid.UUID) []uuid.UUID {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id == uuid.Nil || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// ---- governance roles ----

// RoleInput creates a seat or, as a patch, changes one. A seat names a teammate (user_id) or an
// outside person (person_name, organisation); setting user_id to "" clears it.
type RoleInput struct {
	Role             *string `json:"role"`
	Title            *string `json:"title"`
	UserID           *string `json:"user_id"`
	PersonName       *string `json:"person_name"`
	Organisation     *string `json:"organisation"`
	Responsibilities *string `json:"responsibilities"`
}

// Role is a seat with its holder's name.
type Role struct {
	*ent.ProjectGovernanceRole
	UserName string `json:"user_name"`
}

func roleKind(v string) (string, error) {
	v = strings.TrimSpace(v)
	if !slices.Contains(RoleKinds, v) {
		return "", ValidationError("role must be one of " + strings.Join(RoleKinds, ", "))
	}
	return v, nil
}

func parseUser(raw string, what string) (*uuid.UUID, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	id, err := uuid.Parse(raw)
	if err != nil || id == uuid.Nil {
		return nil, ValidationError(what + " must be a user id")
	}
	return &id, nil
}

func (s *Service) withNames(ctx context.Context, tenantID uuid.UUID, rows []*ent.ProjectGovernanceRole) ([]Role, error) {
	ids := []uuid.UUID{}
	for _, r := range rows {
		if r.UserID != nil {
			ids = append(ids, *r.UserID)
		}
	}
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, ids)
	if err != nil {
		return nil, err
	}
	out := make([]Role, len(rows))
	for i, r := range rows {
		out[i] = Role{ProjectGovernanceRole: r}
		if r.UserID != nil {
			out[i].UserName = names[*r.UserID].Label()
		}
	}
	return out, nil
}

// ListRoles returns the project's governance seats, by role then creation.
func (s *Service) ListRoles(ctx context.Context, tenantID, projectID uuid.UUID) ([]Role, error) {
	rows, err := s.client.ProjectGovernanceRole.Query().Where(entrole.TenantID(tenantID), entrole.ProjectID(projectID)).
		Order(ent.Asc(entrole.FieldRole), ent.Asc(entrole.FieldCreatedAt)).Limit(MaxRoles).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list governance roles: %w", err)
	}
	return s.withNames(ctx, tenantID, rows)
}

// CreateRole adds a seat.
func (s *Service) CreateRole(ctx context.Context, tenantID, projectID uuid.UUID, in RoleInput) (Role, error) {
	if in.Role == nil {
		return Role{}, ValidationError("role is required")
	}
	kind, err := roleKind(*in.Role)
	if err != nil {
		return Role{}, err
	}
	var user *uuid.UUID
	if in.UserID != nil {
		if user, err = parseUser(*in.UserID, "user_id"); err != nil {
			return Role{}, err
		}
	}
	name := ""
	if in.PersonName != nil {
		name = clean(*in.PersonName, MaxNameRunes)
	}
	if user == nil && name == "" {
		return Role{}, ValidationError("pick a teammate or give the person's name")
	}
	var out *ent.ProjectGovernanceRole
	err = txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		if err := checkProject(ctx, tx, tenantID, projectID); err != nil {
			return err
		}
		n, err := tx.ProjectGovernanceRole.Query().Where(entrole.TenantID(tenantID), entrole.ProjectID(projectID)).Count(ctx)
		if err != nil {
			return fmt.Errorf("count governance roles: %w", err)
		}
		if n >= MaxRoles {
			return ValidationError(fmt.Sprintf("a project has at most %d governance seats", MaxRoles))
		}
		if user != nil {
			if err := staff(ctx, tx, tenantID, projectID, []uuid.UUID{*user}, "the teammate"); err != nil {
				return err
			}
		}
		c := tx.ProjectGovernanceRole.Create().SetTenantID(tenantID).SetProjectID(projectID).SetRole(kind).
			SetNillableUserID(user).SetPersonName(name).SetCreatedBy(activity.ActorFrom(ctx))
		if in.Title != nil {
			c.SetTitle(clean(*in.Title, MaxNameRunes))
		}
		if in.Organisation != nil {
			c.SetOrganisation(clean(*in.Organisation, MaxNameRunes))
		}
		if in.Responsibilities != nil {
			r, err := richField("responsibilities", *in.Responsibilities)
			if err != nil {
				return err
			}
			c.SetResponsibilities(r)
		}
		if out, err = c.Save(ctx); err != nil {
			return fmt.Errorf("create governance role: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "governance_role", out.ID, activity.ActionCreated, map[string]any{"role": kind}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventRoleChanged, projectID, tenantID, map[string]any{
			"project_id": projectID.String(), "role_id": out.ID.String(), "role": kind, "action": activity.ActionCreated,
		})
	})
	if err != nil {
		return Role{}, err
	}
	rows, err := s.withNames(ctx, tenantID, []*ent.ProjectGovernanceRole{out})
	if err != nil {
		return Role{}, err
	}
	return rows[0], nil
}

// UpdateRole changes a seat.
func (s *Service) UpdateRole(ctx context.Context, tenantID, projectID, id uuid.UUID, in RoleInput) (Role, error) {
	var out *ent.ProjectGovernanceRole
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := tx.ProjectGovernanceRole.Query().Where(entrole.ID(id), entrole.TenantID(tenantID), entrole.ProjectID(projectID)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load governance role: %w", err)
		}
		u := cur.Update()
		changes := map[string]any{}
		user, name := cur.UserID, cur.PersonName
		if in.Role != nil {
			kind, err := roleKind(*in.Role)
			if err != nil {
				return err
			}
			u.SetRole(kind)
			changes["role"] = kind
		}
		if in.UserID != nil {
			if user, err = parseUser(*in.UserID, "user_id"); err != nil {
				return err
			}
			if user != nil {
				if err := staff(ctx, tx, tenantID, projectID, []uuid.UUID{*user}, "the teammate"); err != nil {
					return err
				}
				u.SetUserID(*user)
			} else {
				u.ClearUserID()
			}
			changes["user_id"] = "changed"
		}
		if in.PersonName != nil {
			name = clean(*in.PersonName, MaxNameRunes)
			u.SetPersonName(name)
			changes["person_name"] = "changed"
		}
		if user == nil && name == "" {
			return ValidationError("pick a teammate or give the person's name")
		}
		if in.Title != nil {
			u.SetTitle(clean(*in.Title, MaxNameRunes))
		}
		if in.Organisation != nil {
			u.SetOrganisation(clean(*in.Organisation, MaxNameRunes))
		}
		if in.Responsibilities != nil {
			r, err := richField("responsibilities", *in.Responsibilities)
			if err != nil {
				return err
			}
			u.SetResponsibilities(r)
			changes["responsibilities"] = "changed"
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("update governance role: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "governance_role", id, activity.ActionUpdated, changes); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventRoleChanged, projectID, tenantID, map[string]any{
			"project_id": projectID.String(), "role_id": id.String(), "role": out.Role, "action": activity.ActionUpdated,
		})
	})
	if err != nil {
		return Role{}, err
	}
	rows, err := s.withNames(ctx, tenantID, []*ent.ProjectGovernanceRole{out})
	if err != nil {
		return Role{}, err
	}
	return rows[0], nil
}

// DeleteRole removes a seat.
func (s *Service) DeleteRole(ctx context.Context, tenantID, projectID, id uuid.UUID) error {
	return txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := tx.ProjectGovernanceRole.Query().Where(entrole.ID(id), entrole.TenantID(tenantID), entrole.ProjectID(projectID)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load governance role: %w", err)
		}
		if err := tx.ProjectGovernanceRole.DeleteOne(cur).Exec(ctx); err != nil {
			return fmt.Errorf("delete governance role: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "governance_role", id, activity.ActionDeleted, map[string]any{"role": cur.Role}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventRoleChanged, projectID, tenantID, map[string]any{
			"project_id": projectID.String(), "role_id": id.String(), "role": cur.Role, "action": activity.ActionDeleted,
		})
	})
}

// ---- RACI ----

// RACIInput creates a row or, as a patch, changes one. A list replaces the whole list.
type RACIInput struct {
	Activity      *string      `json:"activity"`
	TaskID        *string      `json:"task_id"`
	AccountableID *string      `json:"accountable_id"`
	Responsible   *[]uuid.UUID `json:"responsible_ids"`
	Consulted     *[]uuid.UUID `json:"consulted_ids"`
	Informed      *[]uuid.UUID `json:"informed_ids"`
	Position      *int         `json:"position"`
}

// RACIEntry is a row with every named person's name (People, keyed by user id).
type RACIEntry struct {
	*ent.ProjectRACIEntry
	TaskTitle string            `json:"task_title"`
	People    map[string]string `json:"people"`
}

func (s *Service) raciViews(ctx context.Context, tenantID uuid.UUID, rows []*ent.ProjectRACIEntry) ([]RACIEntry, error) {
	ids, tasks := []uuid.UUID{}, []uuid.UUID{}
	for _, r := range rows {
		ids = append(ids, r.AccountableID)
		ids = append(ids, r.ResponsibleIds...)
		ids = append(ids, r.ConsultedIds...)
		ids = append(ids, r.InformedIds...)
		if r.TaskID != nil {
			tasks = append(tasks, *r.TaskID)
		}
	}
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, dedupe(ids))
	if err != nil {
		return nil, err
	}
	titles := map[uuid.UUID]string{}
	if len(tasks) > 0 {
		ts, err := s.client.Task.Query().Where(enttask.TenantID(tenantID), enttask.IDIn(tasks...)).
			Select(enttask.FieldID, enttask.FieldTitle).All(ctx)
		if err != nil {
			return nil, fmt.Errorf("raci task titles: %w", err)
		}
		for _, t := range ts {
			titles[t.ID] = t.Title
		}
	}
	out := make([]RACIEntry, len(rows))
	for i, r := range rows {
		v := RACIEntry{ProjectRACIEntry: r, People: map[string]string{}}
		for _, id := range append(append(append([]uuid.UUID{r.AccountableID}, r.ResponsibleIds...), r.ConsultedIds...), r.InformedIds...) {
			v.People[id.String()] = names[id].Label()
		}
		if r.TaskID != nil {
			v.TaskTitle = titles[*r.TaskID]
		}
		out[i] = v
	}
	return out, nil
}

// ListRACI returns the project's RACI matrix in position order.
func (s *Service) ListRACI(ctx context.Context, tenantID, projectID uuid.UUID) ([]RACIEntry, error) {
	rows, err := s.client.ProjectRACIEntry.Query().Where(entraci.TenantID(tenantID), entraci.ProjectID(projectID)).
		Order(ent.Asc(entraci.FieldPosition), ent.Asc(entraci.FieldCreatedAt)).Limit(MaxRACIRows).All(ctx)
	if err != nil {
		return nil, fmt.Errorf("list raci: %w", err)
	}
	return s.raciViews(ctx, tenantID, rows)
}

// raciRow is a RACI row's validated people.
type raciRow struct {
	accountable                      uuid.UUID
	responsible, consulted, informed []uuid.UUID
}

// checkRACI validates a row: exactly one accountable, at least one responsible, nobody holding two
// letters in the row, everyone on the project's team.
func checkRACI(ctx context.Context, tx *ent.Tx, tenantID, projectID uuid.UUID, r raciRow) error {
	if r.accountable == uuid.Nil {
		return ValidationError("each activity needs exactly one accountable person")
	}
	if len(r.responsible) == 0 {
		return ValidationError("each activity needs at least one responsible person")
	}
	all := append(append(append([]uuid.UUID{r.accountable}, r.responsible...), r.consulted...), r.informed...)
	if len(all) > MaxRACIPeople {
		return ValidationError(fmt.Sprintf("an activity names at most %d people", MaxRACIPeople))
	}
	seen := map[uuid.UUID]string{}
	for letter, ids := range map[string][]uuid.UUID{"responsible": r.responsible, "consulted": r.consulted, "informed": r.informed} {
		for _, id := range ids {
			if prev, ok := seen[id]; ok {
				return ValidationError("a person holds one letter per activity (" + prev + " and " + letter + ")")
			}
			seen[id] = letter
		}
	}
	if _, ok := seen[r.accountable]; ok && seen[r.accountable] != "responsible" {
		return ValidationError("the accountable person cannot also be " + seen[r.accountable])
	}
	return staff(ctx, tx, tenantID, projectID, dedupe(all), "everyone in the RACI matrix")
}

func checkTask(ctx context.Context, tx *ent.Tx, tenantID, projectID uuid.UUID, raw string) (*uuid.UUID, error) {
	id, err := parseUser(raw, "task_id")
	if err != nil || id == nil {
		return nil, err
	}
	ok, err := tx.Task.Query().Where(enttask.ID(*id), enttask.TenantID(tenantID), enttask.ProjectID(projectID)).Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("load task: %w", err)
	}
	if !ok {
		return nil, ValidationError("the task is not in this project")
	}
	return id, nil
}

func raciEvent(ctx context.Context, tx *ent.Tx, tenantID, projectID, id uuid.UUID, action string) error {
	return events.Write(ctx, tx, events.AggregateProject, EventRACIChanged, projectID, tenantID, map[string]any{
		"project_id": projectID.String(), "entry_id": id.String(), "action": action,
	})
}

// CreateRACI adds a row.
func (s *Service) CreateRACI(ctx context.Context, tenantID, projectID uuid.UUID, in RACIInput) (RACIEntry, error) {
	if in.Activity == nil || clean(*in.Activity, MaxNameRunes) == "" {
		return RACIEntry{}, ValidationError("activity is required")
	}
	row := raciRow{}
	if in.AccountableID != nil {
		a, err := parseUser(*in.AccountableID, "accountable_id")
		if err != nil {
			return RACIEntry{}, err
		}
		if a != nil {
			row.accountable = *a
		}
	}
	if in.Responsible != nil {
		row.responsible = dedupe(*in.Responsible)
	}
	if in.Consulted != nil {
		row.consulted = dedupe(*in.Consulted)
	}
	if in.Informed != nil {
		row.informed = dedupe(*in.Informed)
	}
	var out *ent.ProjectRACIEntry
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		if err := checkProject(ctx, tx, tenantID, projectID); err != nil {
			return err
		}
		n, err := tx.ProjectRACIEntry.Query().Where(entraci.TenantID(tenantID), entraci.ProjectID(projectID)).Count(ctx)
		if err != nil {
			return fmt.Errorf("count raci: %w", err)
		}
		if n >= MaxRACIRows {
			return ValidationError(fmt.Sprintf("a RACI matrix has at most %d activities", MaxRACIRows))
		}
		if err := checkRACI(ctx, tx, tenantID, projectID, row); err != nil {
			return err
		}
		c := tx.ProjectRACIEntry.Create().SetTenantID(tenantID).SetProjectID(projectID).SetActivity(clean(*in.Activity, MaxNameRunes)).
			SetAccountableID(row.accountable).SetResponsibleIds(row.responsible).SetConsultedIds(nonNil(row.consulted)).
			SetInformedIds(nonNil(row.informed)).SetPosition(n).SetCreatedBy(activity.ActorFrom(ctx))
		if in.Position != nil {
			c.SetPosition(*in.Position)
		}
		if in.TaskID != nil {
			task, err := checkTask(ctx, tx, tenantID, projectID, *in.TaskID)
			if err != nil {
				return err
			}
			c.SetNillableTaskID(task)
		}
		if out, err = c.Save(ctx); err != nil {
			return fmt.Errorf("create raci: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "raci_entry", out.ID, activity.ActionCreated, map[string]any{"activity": out.Activity}); err != nil {
			return err
		}
		return raciEvent(ctx, tx, tenantID, projectID, out.ID, activity.ActionCreated)
	})
	if err != nil {
		return RACIEntry{}, err
	}
	rows, err := s.raciViews(ctx, tenantID, []*ent.ProjectRACIEntry{out})
	if err != nil {
		return RACIEntry{}, err
	}
	return rows[0], nil
}

func nonNil(ids []uuid.UUID) []uuid.UUID {
	if ids == nil {
		return []uuid.UUID{}
	}
	return ids
}

// UpdateRACI changes a row.
func (s *Service) UpdateRACI(ctx context.Context, tenantID, projectID, id uuid.UUID, in RACIInput) (RACIEntry, error) {
	var out *ent.ProjectRACIEntry
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := tx.ProjectRACIEntry.Query().Where(entraci.ID(id), entraci.TenantID(tenantID), entraci.ProjectID(projectID)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load raci: %w", err)
		}
		row := raciRow{accountable: cur.AccountableID, responsible: cur.ResponsibleIds, consulted: cur.ConsultedIds, informed: cur.InformedIds}
		u := cur.Update()
		if in.Activity != nil {
			a := clean(*in.Activity, MaxNameRunes)
			if a == "" {
				return ValidationError("activity cannot be empty")
			}
			u.SetActivity(a)
		}
		if in.AccountableID != nil {
			a, err := parseUser(*in.AccountableID, "accountable_id")
			if err != nil {
				return err
			}
			row.accountable = uuid.Nil
			if a != nil {
				row.accountable = *a
			}
		}
		if in.Responsible != nil {
			row.responsible = dedupe(*in.Responsible)
		}
		if in.Consulted != nil {
			row.consulted = dedupe(*in.Consulted)
		}
		if in.Informed != nil {
			row.informed = dedupe(*in.Informed)
		}
		if err := checkRACI(ctx, tx, tenantID, projectID, row); err != nil {
			return err
		}
		u.SetAccountableID(row.accountable).SetResponsibleIds(row.responsible).SetConsultedIds(nonNil(row.consulted)).SetInformedIds(nonNil(row.informed))
		if in.Position != nil {
			u.SetPosition(*in.Position)
		}
		if in.TaskID != nil {
			task, err := checkTask(ctx, tx, tenantID, projectID, *in.TaskID)
			if err != nil {
				return err
			}
			if task == nil {
				u.ClearTaskID()
			} else {
				u.SetTaskID(*task)
			}
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("update raci: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "raci_entry", id, activity.ActionUpdated, map[string]any{"activity": out.Activity}); err != nil {
			return err
		}
		return raciEvent(ctx, tx, tenantID, projectID, id, activity.ActionUpdated)
	})
	if err != nil {
		return RACIEntry{}, err
	}
	rows, err := s.raciViews(ctx, tenantID, []*ent.ProjectRACIEntry{out})
	if err != nil {
		return RACIEntry{}, err
	}
	return rows[0], nil
}

// DeleteRACI removes a row.
func (s *Service) DeleteRACI(ctx context.Context, tenantID, projectID, id uuid.UUID) error {
	return txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := tx.ProjectRACIEntry.Query().Where(entraci.ID(id), entraci.TenantID(tenantID), entraci.ProjectID(projectID)).Only(ctx)
		if ent.IsNotFound(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("load raci: %w", err)
		}
		if err := tx.ProjectRACIEntry.DeleteOne(cur).Exec(ctx); err != nil {
			return fmt.Errorf("delete raci: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "raci_entry", id, activity.ActionDeleted, map[string]any{"activity": cur.Activity}); err != nil {
			return err
		}
		return raciEvent(ctx, tx, tenantID, projectID, id, activity.ActionDeleted)
	})
}

// ---- decision log ----

// DecisionInput logs a decision or, as a patch, edits a proposed one.
type DecisionInput struct {
	Title       *string      `json:"title"`
	Context     *string      `json:"context"`
	Decision    *string      `json:"decision"`
	Rationale   *string      `json:"rationale"`
	Impact      *string      `json:"impact"`
	ApproverIDs *[]uuid.UUID `json:"approver_ids"`
}

// VerdictInput is an approver's answer.
type VerdictInput struct {
	Decision string `json:"decision"` // approve | reject
	Comment  string `json:"comment"`
}

// Decision is a log entry with the names of the people on it (People, keyed by user id).
type Decision struct {
	*ent.ProjectDecision
	People map[string]string `json:"people"`
}

func (s *Service) decisionViews(ctx context.Context, tenantID uuid.UUID, rows []*ent.ProjectDecision) ([]Decision, error) {
	ids := []uuid.UUID{}
	for _, d := range rows {
		ids = append(ids, d.ProposedBy)
		ids = append(ids, d.ApproverIds...)
	}
	names, err := people.Lookup(ctx, s.client.ProjectsUser, tenantID, dedupe(ids))
	if err != nil {
		return nil, err
	}
	out := make([]Decision, len(rows))
	for i, d := range rows {
		v := Decision{ProjectDecision: d, People: map[string]string{}}
		for _, id := range append([]uuid.UUID{d.ProposedBy}, d.ApproverIds...) {
			v.People[id.String()] = names[id].Label()
		}
		out[i] = v
	}
	return out, nil
}

// DecisionFilter narrows the log.
type DecisionFilter struct {
	Status string
	Limit  int
	Offset int
}

// ListDecisions returns one page of the log, newest first.
func (s *Service) ListDecisions(ctx context.Context, tenantID, projectID uuid.UUID, f DecisionFilter) ([]Decision, int, error) {
	q := s.client.ProjectDecision.Query().Where(entdecision.TenantID(tenantID), entdecision.ProjectID(projectID))
	if f.Status != "" {
		q = q.Where(entdecision.Status(f.Status))
	}
	total, err := q.Clone().Count(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("count decisions: %w", err)
	}
	if f.Limit <= 0 {
		f.Limit = 20
	}
	rows, err := q.Order(ent.Desc(entdecision.FieldNumber)).Offset(f.Offset).Limit(f.Limit).All(ctx)
	if err != nil {
		return nil, 0, fmt.Errorf("list decisions: %w", err)
	}
	out, err := s.decisionViews(ctx, tenantID, rows)
	return out, total, err
}

// GetDecision returns one log entry.
func (s *Service) GetDecision(ctx context.Context, tenantID, projectID, id uuid.UUID) (Decision, error) {
	d, err := s.client.ProjectDecision.Query().Where(entdecision.ID(id), entdecision.TenantID(tenantID), entdecision.ProjectID(projectID)).Only(ctx)
	if ent.IsNotFound(err) {
		return Decision{}, ErrNotFound
	}
	if err != nil {
		return Decision{}, fmt.Errorf("load decision: %w", err)
	}
	out, err := s.decisionViews(ctx, tenantID, []*ent.ProjectDecision{d})
	if err != nil {
		return Decision{}, err
	}
	return out[0], nil
}

func decisionPayload(d *ent.ProjectDecision) map[string]any {
	return map[string]any{
		"project_id": d.ProjectID.String(), "decision_id": d.ID.String(), "number": d.Number, "title": d.Title, "status": d.Status,
	}
}

// lockDecision locks and loads a decision for the transaction.
func lockDecision(ctx context.Context, tx *ent.Tx, tenantID, projectID, id uuid.UUID) (*ent.ProjectDecision, error) {
	rows, err := tx.QueryContext(ctx, `SELECT id FROM project_decisions WHERE id = $1 AND tenant_id = $2 AND project_id = $3 FOR UPDATE`, id, tenantID, projectID)
	if err != nil {
		return nil, fmt.Errorf("lock decision: %w", err)
	}
	found := rows.Next()
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("lock decision: %w", err)
	}
	if !found {
		return nil, ErrNotFound
	}
	return tx.ProjectDecision.Query().Where(entdecision.ID(id)).Only(ctx)
}

// LogDecision adds a decision to the log, numbered after the project's last one (the project row
// is locked so two loggers never take the same number). With approvers it starts proposed; with
// none it is recorded as approved by the person logging it.
func (s *Service) LogDecision(ctx context.Context, tenantID, projectID uuid.UUID, in DecisionInput) (Decision, error) {
	if in.Title == nil || clean(*in.Title, MaxNameRunes) == "" {
		return Decision{}, ValidationError("title is required")
	}
	actor := activity.ActorFrom(ctx)
	approvers := []uuid.UUID{}
	if in.ApproverIDs != nil {
		approvers = dedupe(*in.ApproverIDs)
	}
	if len(approvers) > MaxApprovers {
		return Decision{}, ValidationError(fmt.Sprintf("a decision names at most %d approvers", MaxApprovers))
	}
	impact := ""
	if in.Impact != nil {
		impact = strings.TrimSpace(*in.Impact)
	}
	if !slices.Contains(decisionImpacts, impact) {
		return Decision{}, ValidationError("impact must be scope, schedule, cost, quality, other or empty")
	}
	texts := map[string]string{}
	for name, v := range map[string]*string{"context": in.Context, "decision": in.Decision, "rationale": in.Rationale} {
		if v == nil {
			continue
		}
		t, err := richField(name, *v)
		if err != nil {
			return Decision{}, err
		}
		texts[name] = t
	}
	var out *ent.ProjectDecision
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT id FROM projects WHERE id = $1 AND tenant_id = $2 FOR UPDATE`, projectID, tenantID)
		if err != nil {
			return fmt.Errorf("lock project: %w", err)
		}
		found := rows.Next()
		if err := rows.Close(); err != nil {
			return fmt.Errorf("lock project: %w", err)
		}
		if !found {
			return ErrNotFound
		}
		if err := staff(ctx, tx, tenantID, projectID, approvers, "every approver"); err != nil {
			return err
		}
		last, err := tx.ProjectDecision.Query().Where(entdecision.TenantID(tenantID), entdecision.ProjectID(projectID)).
			Order(ent.Desc(entdecision.FieldNumber)).Select(entdecision.FieldNumber).First(ctx)
		next := 1
		switch {
		case ent.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("last decision: %w", err)
		default:
			next = last.Number + 1
		}
		if next > MaxDecisions {
			return ValidationError(fmt.Sprintf("a project's log holds at most %d decisions", MaxDecisions))
		}
		status := DecisionProposed
		if len(approvers) == 0 {
			status = DecisionApproved
		}
		c := tx.ProjectDecision.Create().SetTenantID(tenantID).SetProjectID(projectID).SetNumber(next).
			SetTitle(clean(*in.Title, MaxNameRunes)).SetContext(texts["context"]).SetDecision(texts["decision"]).
			SetRationale(texts["rationale"]).SetImpact(impact).SetStatus(status).SetProposedBy(actor).
			SetApproverIds(approvers).SetApprovals([]govmodel.Approval{})
		if status == DecisionApproved {
			c.SetDecidedAt(time.Now().UTC())
		}
		if out, err = c.Save(ctx); err != nil {
			return fmt.Errorf("log decision: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "decision", out.ID, activity.ActionCreated, map[string]any{
			"number": out.Number, "title": out.Title, "status": status,
		}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventDecisionLogged, projectID, tenantID, decisionPayload(out))
	})
	if err != nil {
		return Decision{}, err
	}
	views, err := s.decisionViews(ctx, tenantID, []*ent.ProjectDecision{out})
	if err != nil {
		return Decision{}, err
	}
	return views[0], nil
}

// UpdateDecision edits a proposed decision. Changing the approvers clears the verdicts given so far.
func (s *Service) UpdateDecision(ctx context.Context, tenantID, projectID, id uuid.UUID, in DecisionInput) (Decision, error) {
	var out *ent.ProjectDecision
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := lockDecision(ctx, tx, tenantID, projectID, id)
		if err != nil {
			return err
		}
		if cur.Status != DecisionProposed {
			return &StateError{Code: "decision_closed", Msg: "only a proposed decision can be edited"}
		}
		u := cur.Update()
		changes := map[string]any{}
		if in.Title != nil {
			t := clean(*in.Title, MaxNameRunes)
			if t == "" {
				return ValidationError("title cannot be empty")
			}
			u.SetTitle(t)
			changes["title"] = t
		}
		for name, v := range map[string]*string{"context": in.Context, "decision": in.Decision, "rationale": in.Rationale} {
			if v == nil {
				continue
			}
			t, err := richField(name, *v)
			if err != nil {
				return err
			}
			switch name {
			case "context":
				u.SetContext(t)
			case "decision":
				u.SetDecision(t)
			case "rationale":
				u.SetRationale(t)
			}
			changes[name] = "changed"
		}
		if in.Impact != nil {
			impact := strings.TrimSpace(*in.Impact)
			if !slices.Contains(decisionImpacts, impact) {
				return ValidationError("impact must be scope, schedule, cost, quality, other or empty")
			}
			u.SetImpact(impact)
		}
		if in.ApproverIDs != nil {
			approvers := dedupe(*in.ApproverIDs)
			if len(approvers) == 0 {
				return ValidationError("a proposed decision keeps at least one approver")
			}
			if len(approvers) > MaxApprovers {
				return ValidationError(fmt.Sprintf("a decision names at most %d approvers", MaxApprovers))
			}
			if err := staff(ctx, tx, tenantID, projectID, approvers, "every approver"); err != nil {
				return err
			}
			if !slices.Equal(approvers, cur.ApproverIds) {
				u.SetApproverIds(approvers).SetApprovals([]govmodel.Approval{})
				changes["approvers"] = len(approvers)
			}
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("update decision: %w", err)
		}
		return record(ctx, tx, tenantID, projectID, "decision", id, activity.ActionUpdated, changes)
	})
	if err != nil {
		return Decision{}, err
	}
	views, err := s.decisionViews(ctx, tenantID, []*ent.ProjectDecision{out})
	if err != nil {
		return Decision{}, err
	}
	return views[0], nil
}

// Decide records an approver's verdict on a proposed decision: the first rejection rejects it, the
// last approval approves it. Only an approver named on the decision may answer, once.
func (s *Service) Decide(ctx context.Context, tenantID, projectID, id uuid.UUID, in VerdictInput) (Decision, error) {
	actor := activity.ActorFrom(ctx)
	comment := strings.TrimSpace(in.Comment)
	if len([]rune(comment)) > MaxCommentRunes {
		return Decision{}, ValidationError(fmt.Sprintf("the comment is at most %d characters", MaxCommentRunes))
	}
	if in.Decision != "approve" && in.Decision != "reject" {
		return Decision{}, ValidationError("decision must be approve or reject")
	}
	if in.Decision == "reject" && comment == "" {
		return Decision{}, ValidationError("say why you reject it")
	}
	// An approval is a sign-off: keep a fixed copy of the approver's saved signature. None saved
	// (or auth-api down) approves unsigned.
	sig := signoff.Capture(ctx, s.sigs, tenantID, actor, in.Decision == "approve")
	var out *ent.ProjectDecision
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := lockDecision(ctx, tx, tenantID, projectID, id)
		if err != nil {
			return err
		}
		if cur.Status != DecisionProposed {
			return &StateError{Code: "decision_closed", Msg: "this decision is no longer waiting for approval"}
		}
		if actor == uuid.Nil || !slices.Contains(cur.ApproverIds, actor) {
			return ErrNotApprover
		}
		for _, a := range cur.Approvals {
			if a.UserID == actor {
				return &StateError{Code: "already_answered", Msg: "you already answered this decision"}
			}
		}
		now := time.Now().UTC()
		approvals := append(slices.Clone(cur.Approvals), govmodel.Approval{
			UserID: actor, Decision: in.Decision, Comment: comment, At: now,
			SignatureVersion: sig.Version, SignatureKey: sig.Key, SignatureUnsigned: sig.Unsigned,
		})
		status := DecisionProposed
		if in.Decision == "reject" {
			status = DecisionRejected
		} else if len(approvals) == len(cur.ApproverIds) {
			status = DecisionApproved
		}
		u := cur.Update().SetApprovals(approvals).SetStatus(status)
		if status != DecisionProposed {
			u.SetDecidedAt(now)
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("decide: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "decision", id, activity.ActionUpdated, map[string]any{
			"verdict": in.Decision, "comment": comment, "status": map[string]any{"from": cur.Status, "to": status},
		}); err != nil {
			return err
		}
		if status == DecisionProposed {
			return nil
		}
		return events.Write(ctx, tx, events.AggregateProject, EventDecisionDecided, projectID, tenantID, decisionPayload(out))
	})
	if err != nil {
		return Decision{}, err
	}
	views, err := s.decisionViews(ctx, tenantID, []*ent.ProjectDecision{out})
	if err != nil {
		return Decision{}, err
	}
	return views[0], nil
}

// Supersede marks an approved decision as replaced, optionally by a later decision of the project.
func (s *Service) Supersede(ctx context.Context, tenantID, projectID, id uuid.UUID, by *uuid.UUID) (Decision, error) {
	var out *ent.ProjectDecision
	err := txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := lockDecision(ctx, tx, tenantID, projectID, id)
		if err != nil {
			return err
		}
		if cur.Status != DecisionApproved {
			return &StateError{Code: "decision_not_approved", Msg: "only an approved decision can be superseded"}
		}
		u := cur.Update().SetStatus(DecisionSuperseded)
		if by != nil {
			if *by == id {
				return ValidationError("a decision cannot supersede itself")
			}
			ok, err := tx.ProjectDecision.Query().Where(entdecision.ID(*by), entdecision.TenantID(tenantID), entdecision.ProjectID(projectID)).Exist(ctx)
			if err != nil {
				return fmt.Errorf("load superseding decision: %w", err)
			}
			if !ok {
				return ValidationError("the superseding decision is not in this project's log")
			}
			u.SetSupersededBy(*by)
		}
		if out, err = u.Save(ctx); err != nil {
			return fmt.Errorf("supersede decision: %w", err)
		}
		if err := record(ctx, tx, tenantID, projectID, "decision", id, activity.ActionUpdated, map[string]any{
			"status": map[string]any{"from": DecisionApproved, "to": DecisionSuperseded},
		}); err != nil {
			return err
		}
		return events.Write(ctx, tx, events.AggregateProject, EventDecisionDecided, projectID, tenantID, decisionPayload(out))
	})
	if err != nil {
		return Decision{}, err
	}
	views, err := s.decisionViews(ctx, tenantID, []*ent.ProjectDecision{out})
	if err != nil {
		return Decision{}, err
	}
	return views[0], nil
}

// DeleteDecision removes a proposed decision; a decided one stays in the log.
func (s *Service) DeleteDecision(ctx context.Context, tenantID, projectID, id uuid.UUID) error {
	return txn.Run(ctx, s.client, func(tx *ent.Tx) error {
		cur, err := lockDecision(ctx, tx, tenantID, projectID, id)
		if err != nil {
			return err
		}
		if cur.Status != DecisionProposed {
			return &StateError{Code: "decision_closed", Msg: "a decided entry stays in the log; supersede it instead"}
		}
		if err := tx.ProjectDecision.DeleteOne(cur).Exec(ctx); err != nil {
			return fmt.Errorf("delete decision: %w", err)
		}
		return record(ctx, tx, tenantID, projectID, "decision", id, activity.ActionDeleted, map[string]any{"number": cur.Number, "title": cur.Title})
	})
}
