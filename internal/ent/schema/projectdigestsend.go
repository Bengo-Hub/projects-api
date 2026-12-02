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

// ProjectDigestSend records that a person's weekly digest went out for one ISO week (sprint 7). The
// unique (tenant, user, week) row is written in the same transaction as the digest event, so a
// rerun of the job, on any pod, never sends a second digest for the same week.
type ProjectDigestSend struct {
	ent.Schema
}

func (ProjectDigestSend) Annotations() []schema.Annotation {
	return []schema.Annotation{entsql.Annotation{Table: "project_digest_sends"}}
}

func (ProjectDigestSend) Fields() []ent.Field {
	return []ent.Field{
		field.UUID("id", uuid.UUID{}).Default(uuid.New).Immutable(),
		field.UUID("tenant_id", uuid.UUID{}),
		field.UUID("user_id", uuid.UUID{}),
		field.String("week").Comment("ISO week, e.g. 2026-W47"),
		field.Time("sent_at").Default(time.Now).Immutable(),
	}
}

func (ProjectDigestSend) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("tenant_id", "user_id", "week").Unique(),
	}
}
