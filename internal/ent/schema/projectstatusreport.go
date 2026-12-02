package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"

	"github.com/bengobox/projects-service/internal/reportmodel"
)

// ProjectStatusReport is one status report of a project for one period (sprint 7): RAG ratings,
// the narrative, highlights, and the risks, milestones, KPIs and financial snapshot the auto-fill
// took from the project. A draft is edited by the project manager; a published report is frozen
// and may be shared with the project's clients in the portal (sprint 14, US-14.5).
type ProjectStatusReport struct {
	ent.Schema
}

func (ProjectStatusReport) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "project_status_reports"}}
}

func (ProjectStatusReport) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}),
		field.UUID("project_id", uuid.UUID{}),
		field.String("title").NotEmpty(),
		field.Time("period_start").Comment("first day of the period (date)"),
		field.Time("period_end").Comment("last day of the period (date)"),
		field.String("status").Default("draft").Comment("draft | published"),
		field.String("rag_overall").Default(""),
		field.String("rag_schedule").Default(""),
		field.String("rag_cost").Default(""),
		field.String("rag_scope").Default(""),
		field.Text("narrative").Default("").Comment("sanitised rich text"),
		field.JSON("highlights", []string{}).Optional(),
		field.JSON("risks", []reportmodel.RiskLine{}).Optional(),
		field.JSON("milestones", []reportmodel.MilestoneLine{}).Optional(),
		field.JSON("kpis", reportmodel.KPIs{}).Optional(),
		field.JSON("financials", &reportmodel.Financials{}).Optional(),
		field.JSON("suggested", reportmodel.Suggestion{}).Optional(),
		field.Time("filled_at").Optional().Nillable(),
		field.Bool("client_visible").Default(false),
		field.Bool("include_financials").Default(false),
		field.Time("shared_at").Optional().Nillable(),
		field.UUID("shared_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("published_at").Optional().Nillable(),
		field.UUID("published_by", uuid.UUID{}).Optional().Nillable(),
		field.UUID("created_by", uuid.UUID{}).Optional(),
		field.UUID("updated_by", uuid.UUID{}).Optional().Nillable(),
		field.Time("created_at").Default(time.Now).Immutable(),
		field.Time("updated_at").Default(time.Now).UpdateDefault(time.Now),
	}
}

// Indexes: one report per project and period, a project's history newest period first, and the
// portal's list of shared reports. The two long generated names pass Postgres's 63 character limit,
// so they carry their own.
func (ProjectStatusReport) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "project_id", "period_start", "period_end").Unique().StorageKey("projectstatusreport_period"),
		index.Fields("tenant_id", "project_id", "period_end"),
		index.Fields("tenant_id", "project_id", "client_visible", "period_end").StorageKey("projectstatusreport_shared"),
	}
}
