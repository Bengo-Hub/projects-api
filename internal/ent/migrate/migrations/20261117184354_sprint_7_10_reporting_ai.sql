-- Sprints 7 and 10: status reports, governance (roles, RACI, decision log), weekly digest sends and the AI usage log.
-- Create "ai_usages" table
CREATE TABLE "ai_usages" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "user_id" uuid NULL, "project_id" uuid NULL, "feature" character varying NOT NULL, "status" character varying NOT NULL, "reason" character varying NULL, "credit_key" character varying NOT NULL, "credits_charged" bigint NOT NULL DEFAULT 0, "exempt" boolean NOT NULL DEFAULT false, "replayed" boolean NOT NULL DEFAULT false, "total_tokens" bigint NOT NULL DEFAULT 0, "created_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "aiusage_tenant_id_created_at" to table: "ai_usages"
CREATE INDEX "aiusage_tenant_id_created_at" ON "ai_usages" ("tenant_id", "created_at");
-- Create index "aiusage_tenant_id_feature_created_at" to table: "ai_usages"
CREATE INDEX "aiusage_tenant_id_feature_created_at" ON "ai_usages" ("tenant_id", "feature", "created_at");
-- Create "project_decisions" table
CREATE TABLE "project_decisions" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "project_id" uuid NOT NULL, "number" bigint NOT NULL, "title" character varying NOT NULL, "context" text NOT NULL DEFAULT '', "decision" text NOT NULL DEFAULT '', "rationale" text NOT NULL DEFAULT '', "impact" character varying NOT NULL DEFAULT '', "status" character varying NOT NULL DEFAULT 'proposed', "proposed_by" uuid NOT NULL, "approver_ids" jsonb NULL, "approvals" jsonb NULL, "decided_at" timestamptz NULL, "superseded_by" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "projectdecision_tenant_id_project_id_number" to table: "project_decisions"
CREATE UNIQUE INDEX "projectdecision_tenant_id_project_id_number" ON "project_decisions" ("tenant_id", "project_id", "number");
-- Create index "projectdecision_tenant_id_status" to table: "project_decisions"
CREATE INDEX "projectdecision_tenant_id_status" ON "project_decisions" ("tenant_id", "status");
-- Create "project_digest_sends" table
CREATE TABLE "project_digest_sends" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "user_id" uuid NOT NULL, "week" character varying NOT NULL, "sent_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "projectdigestsend_tenant_id_user_id_week" to table: "project_digest_sends"
CREATE UNIQUE INDEX "projectdigestsend_tenant_id_user_id_week" ON "project_digest_sends" ("tenant_id", "user_id", "week");
-- Create "project_governance_roles" table
CREATE TABLE "project_governance_roles" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "project_id" uuid NOT NULL, "role" character varying NOT NULL, "title" character varying NOT NULL DEFAULT '', "user_id" uuid NULL, "person_name" character varying NOT NULL DEFAULT '', "organisation" character varying NOT NULL DEFAULT '', "responsibilities" text NOT NULL DEFAULT '', "created_by" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "projectgovernancerole_tenant_id_project_id_role" to table: "project_governance_roles"
CREATE INDEX "projectgovernancerole_tenant_id_project_id_role" ON "project_governance_roles" ("tenant_id", "project_id", "role");
-- Create "project_raci_entries" table
CREATE TABLE "project_raci_entries" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "project_id" uuid NOT NULL, "activity" character varying NOT NULL, "task_id" uuid NULL, "accountable_id" uuid NOT NULL, "responsible_ids" jsonb NULL, "consulted_ids" jsonb NULL, "informed_ids" jsonb NULL, "position" bigint NOT NULL DEFAULT 0, "created_by" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "projectracientry_tenant_id_project_id_position" to table: "project_raci_entries"
CREATE INDEX "projectracientry_tenant_id_project_id_position" ON "project_raci_entries" ("tenant_id", "project_id", "position");
-- Create "project_status_reports" table
CREATE TABLE "project_status_reports" ("id" uuid NOT NULL, "tenant_id" uuid NOT NULL, "project_id" uuid NOT NULL, "title" character varying NOT NULL, "period_start" timestamptz NOT NULL, "period_end" timestamptz NOT NULL, "status" character varying NOT NULL DEFAULT 'draft', "rag_overall" character varying NOT NULL DEFAULT '', "rag_schedule" character varying NOT NULL DEFAULT '', "rag_cost" character varying NOT NULL DEFAULT '', "rag_scope" character varying NOT NULL DEFAULT '', "narrative" text NOT NULL DEFAULT '', "highlights" jsonb NULL, "risks" jsonb NULL, "milestones" jsonb NULL, "kpis" jsonb NULL, "financials" jsonb NULL, "suggested" jsonb NULL, "filled_at" timestamptz NULL, "client_visible" boolean NOT NULL DEFAULT false, "include_financials" boolean NOT NULL DEFAULT false, "shared_at" timestamptz NULL, "shared_by" uuid NULL, "published_at" timestamptz NULL, "published_by" uuid NULL, "created_by" uuid NULL, "updated_by" uuid NULL, "created_at" timestamptz NOT NULL, "updated_at" timestamptz NOT NULL, PRIMARY KEY ("id"));
-- Create index "projectstatusreport_period" to table: "project_status_reports"
CREATE UNIQUE INDEX "projectstatusreport_period" ON "project_status_reports" ("tenant_id", "project_id", "period_start", "period_end");
-- Create index "projectstatusreport_shared" to table: "project_status_reports"
CREATE INDEX "projectstatusreport_shared" ON "project_status_reports" ("tenant_id", "project_id", "client_visible", "period_end");
-- Create index "projectstatusreport_tenant_id_project_id_period_end" to table: "project_status_reports"
CREATE INDEX "projectstatusreport_tenant_id_project_id_period_end" ON "project_status_reports" ("tenant_id", "project_id", "period_end");
