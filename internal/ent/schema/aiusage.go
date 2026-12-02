package schema

import (
	"time"

	"entgo.io/ent"
	"entgo.io/ent/dialect/entsql"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/google/uuid"
)

// AIUsage is one AI assistant request (sprint 10): who asked, for which feature and project, how
// it ended, the tokens marketflow-ai reported and the AI credits spent. The credits themselves
// live in subscriptions-api's ledger; this row is the projects-side usage log. No prompt or answer
// text is kept.
type AIUsage struct {
	ent.Schema
}

func (AIUsage) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "ai_usages"}}
}

func (AIUsage) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}),
		field.UUID("user_id", uuid.UUID{}).Optional().Nillable().Comment("auth user who asked; empty for a service caller"),
		field.UUID("project_id", uuid.UUID{}).Optional().Nillable(),
		field.String("feature").Comment("task_breakdown, status_summary, risk_suggestions, estimates or search"),
		field.String("status").Comment("completed, refused (credits) or failed (AI unavailable)"),
		field.String("reason").Optional().Comment("the wallet's refusal reason or the failure kind"),
		field.String("credit_key").Comment("the subscriptions-api spend key"),
		field.Int64("credits_charged").Default(0),
		field.Bool("exempt").Default(false),
		field.Bool("replayed").Default(false),
		field.Int("total_tokens").Default(0),
		field.Time("created_at").Default(time.Now).Immutable(),
	}
}

// Indexes: the tenant's usage page (newest first) and the per-feature totals of a period.
func (AIUsage) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "created_at"),
		index.Fields("tenant_id", "feature", "created_at"),
	}
}
