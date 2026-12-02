package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/govmodel"
)

// Governance (sprint 7, US-7.1): who governs a project, who does what (RACI) and the decisions
// taken on the way, with their rationale and approvals.

// ProjectGovernanceRole is one seat in a project's governance structure: a sponsor, a steering
// committee member, a board member and so on. The seat holds a teammate (user_id) or, for someone
// outside the organisation, a name and organisation only.
type ProjectGovernanceRole struct {
	ent.Schema
}

func (ProjectGovernanceRole) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "project_governance_roles"}}
}

func (ProjectGovernanceRole) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}),
		field.UUID("project_id", uuid.UUID{}),
		field.String("role").Comment("sponsor | steering_committee | project_board | project_manager | quality_assurance | stakeholder | other"),
		field.String("title").Default("").Comment("the seat's own name, e.g. Chair"),
		field.UUID("user_id", uuid.UUID{}).Optional().Nillable(),
		field.String("person_name").Default(""),
		field.String("organisation").Default(""),
		field.Text("responsibilities").Default(""),
		field.UUID("created_by", uuid.UUID{}).Optional(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (ProjectGovernanceRole) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "project_id", "role"),
	}
}

// ProjectRACIEntry is one row of a project's RACI matrix: an activity (optionally a task) with
// exactly one accountable teammate and the responsible, consulted and informed ones.
type ProjectRACIEntry struct {
	ent.Schema
}

func (ProjectRACIEntry) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "project_raci_entries"}}
}

func (ProjectRACIEntry) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}),
		field.UUID("project_id", uuid.UUID{}),
		field.String("activity").NotEmpty(),
		field.UUID("task_id", uuid.UUID{}).Optional().Nillable(),
		field.UUID("accountable_id", uuid.UUID{}),
		field.JSON("responsible_ids", []uuid.UUID{}).Optional(),
		field.JSON("consulted_ids", []uuid.UUID{}).Optional(),
		field.JSON("informed_ids", []uuid.UUID{}).Optional(),
		field.Int("position").Default(0),
		field.UUID("created_by", uuid.UUID{}).Optional(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

func (ProjectRACIEntry) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "project_id", "position"),
	}
}

// ProjectDecision is one entry of a project's decision log: what was decided, why, and who
// approved it. With approvers named it starts proposed and becomes approved once every approver
// approves, or rejected at the first rejection; without approvers it is recorded as approved.
type ProjectDecision struct {
	ent.Schema
}

func (ProjectDecision) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "project_decisions"}}
}

func (ProjectDecision) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}),
		field.UUID("project_id", uuid.UUID{}),
		field.Int("number").Comment("per project, from 1"),
		field.String("title").NotEmpty(),
		field.Text("context").Default("").Comment("sanitised rich text"),
		field.Text("decision").Default("").Comment("sanitised rich text: what was decided"),
		field.Text("rationale").Default("").Comment("sanitised rich text"),
		field.String("impact").Default("").Comment("scope | schedule | cost | quality | other, or empty"),
		field.String("status").Default("proposed").Comment("proposed | approved | rejected | superseded"),
		field.UUID("proposed_by", uuid.UUID{}),
		field.JSON("approver_ids", []uuid.UUID{}).Optional(),
		field.JSON("approvals", []govmodel.Approval{}).Optional(),
		field.Time("decided_at").Optional().Nillable(),
		field.UUID("superseded_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

// Indexes: the log in number order (unique per project) and the tenant's open proposals, which
// the weekly digest scans for pending approvals.
func (ProjectDecision) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "project_id", "number").Unique(),
		index.Fields("tenant_id", "status"),
	}
}
