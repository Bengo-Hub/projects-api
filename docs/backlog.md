# Projects API Backlog

**Last updated:** 2026-11-16. Built by checking `plan.md`, `docs/sprints/*.md`, `docs/erd.md` and `docs/integrations.md` against the code. Each item names the doc it came from. The budgets, planning, project costing and BI plan is complete here; its items are under Done. UI gaps live in `projects-service/projects-ui/docs/backlog.md`. Work order and gating: `plan.md` section 10.

## Hardening, sprint 0b (found in the 2026-11-16 audit)

- Only QA routes checked permission codes, and they read them from the JWT, which never carries service codes (shared-docs trinity pattern), so only admins passed. Every other route let any signed-in tenant user read and write. Fix: real local RBAC (registry, system roles, JIT default role, `auth/me`) checked on every route group, plus project membership scoping.
- The activity feed had read routes but no writer, so it was always empty. Fix: one activity writer called inside every mutating transaction.
- Outbox rows were written in their own transaction on a second database pool. Fix: write them in the domain transaction.
- `checkCircular` loaded the whole tenant dependency graph on every new dependency. Fix: recursive CTE.
- Tender numbers used COUNT+1 and could repeat. Fix: race-free counter.
- Tasks had no index on `assignee_id` or `parent_id`; Gantt data and task comments were unbounded.
- `task.go` and `tender.go` parsed paging by hand; some 500 responses returned raw error text.
- S2S requests could set the tenant through a header. Fix: path tenant only.
- `migrations.go` never used its embedded files, so a container without the folder fell back to auto-create.
- Shared libs behind: auth-client (old replace), httpware, cache, pagination, shared-events, shared-service-client.
- `GET /` redirected to Swagger, which is not mounted.

## Approver signatures (built 2026-12-14)

Done: an approved change request or tender section keeps a fixed private copy of the approver's
auth-api signature (key and version in the record's metadata), and the new change request PDF
prints it on the "Approved by" line. See "Approver signatures" in `docs/architecture.md`.

Open:
- Signature copies (`projects/<tenant>/signatures/...`) stay in object storage when a tenant is
  purged, because nothing here deletes tenant media yet. Add them with attachments when the purge
  lands. Source: 2026-12-14 signatures work.
- The tender go/no-go decision, governance decisions and the QA acceptance sign-off do not keep a
  signature yet. I add them when each gets a printed document. Source: 2026-12-14 signatures work.
- Tender sections have no PDF that prints the kept copy. Source: 2026-12-14 signatures work.

## Access management, sprint 17 (built 2026-11-17)

Done: team and role management inside projects (`docs/api.md`, "Team, roles and access";
`docs/sprints/sprint-17-access-management.md`). The follow ups of the same day closed what it
left open: the client portal callback checks the PKCE `state`, tender committees pick people from
`GET /people` (which now also takes `projects.tenders.manage`), and projects-ui has a person
screen with effective permissions, and the committee list names its members (`user_name`,
`email`) from one batched lookup. Nothing from it is still open.

## New sprints 12 to 16 (2026-11-16)

See `docs/sprints/sprint-12-work-management-core.md` to `sprint-16-planning-depth.md`.

### Planning depth, sprint 16 (API built 2026-11-17)

Done: workload against capacity, baselines with the slips report and the Gantt baseline, the risk
register and heat map, change requests with local approval, date shifts and the treasury budget
push, project templates (three system ones seeded), recurring tasks, status rules and automations
(`docs/api.md`, "Planning depth"). Still open:

- Capacity from ERP: erp-api has no per-employee working hours read, so capacity is a tenant
  setting (40 hours by default, per person overrides). Add an ERP S2S read once shifts are assigned
  to employees, and subtract leave.
- `actual_hours` in a status rule reads the task's `metadata.actual_hours`, not the hours logged in
  ERP timesheets. Reading ERP inside a status change would put a network call in the transaction; a
  cached per-task logged hours figure is the follow-up.
- Notices (2026-11-17): notifications-api now sends `project.task.automation_notice` (fanned out
  per recipient id), `project.change_request.review_requested` and `project.change_request.decided`
  by email, and the client thread and invited client review notices of sprint 14. Still open:
  WhatsApp templates for the five new notice types (Meta approval), a consumer for the risk
  events, and the change request page the review notice links to.
- Recurring copies do not carry the checklist; a new occurrence starts without one.
- Holidays are not working days aware: workload spreads over Monday to Friday only.
- The UI for all eight stories (projects-ui).

### Billing and profitability, sprint 15 (built 2026-11-17)

Done: milestone prices and invoices, time invoices for a period, retainer month invoices, the
billing overview, labour cost and margin to date, the per-client rollup and the portal's invoice
list (`docs/api.md`, "Billing and profitability"). Still open:

- Retainer overage and monthly usage: hours over the allowance are not billed automatically, and the
  rollover rule is stored but not applied. Needs an ERP read of a project's hours by month.
- A notice to the client when a project invoice is sent belongs to treasury's own send flow; check
  that treasury's invoice email names the project once the first tenant bills from projects.

## Project finance, done 2026-09-29

- Commercial terms in project metadata: `billing_type` (fixed, time_and_materials, non_billable), `contract_value`, `crm_contact_id`/`crm_contact_name` (a marketflow CRM contact) and `cost_center_id`/`cost_center_name` (a treasury cost centre), validated on create and update. Metadata updates merge (null removes a key). The financials response has a `commercial` block: fixed price margin at completion (contract value less EAC) and unbilled; time and materials margin to date (invoiced less cost). `GET /lookups/contacts?q=` (marketflow S2S search) and `GET /lookups/cost-centers` (treasury S2S list) feed the pickers. Commits `4c876f7`, projects-ui `4d46e68`, treasury `08cc2a8`. Source: sprint-3, sprint-5.

## Done (plan budgets-planning-projects-bi-2026-09-27, updated 2026-09-28)

Correctness and security:

- Tenant guard: `X-Tenant-ID` or the path tenant must match the JWT tenant claim (fills a missing header). Commit `881c693`.
- Tender metrics in one `GROUP BY status` with values, win rate and pipeline value. Commit `881c693`.
- Page sizes capped at 100 (`page_size` accepted as an alias of `limit`); sub-lists bounded at 500. Commit `881c693`.
- Project summary and financials task stats counted in SQL. Commits `881c693`, `9aa3f7f`.
- Dependency cycle check in one tenant-scoped query. Commit `881c693`.
- Indexes on every tenant-scoped read path (projects, tasks incl. the trend windows, milestones, members, comments, activities, attachments, dependencies, tender sub-resources, user roles, outbox pending poll); only tenders had any before. Migration `20260928163438_add_query_indexes`, commit `8a87dd5`.

Project finance (gated on `budget_tracking`, T3):

- Dead `Budget`, `Expense` and `TimeLog` tables dropped; treasury owns budgets. Commit `ef19f50`.
- Task `start_date`, `estimated_hours`, `progress_pct`. Commit `ef19f50`.
- Treasury client; `GET /financials/projects/{id}` with EVM (BAC, AC, PV, EV, CPI, SPI, EAC, ETC, VAC) and `GET /financials/portfolio` with RAG health, one batched treasury call per page. Commits `ef19f50`, `9aa3f7f`.
- Budget proxy under `/financials/projects/{id}/budgets` (list, create, update, submit) to treasury project budgets. Commit `ef19f50`.
- `project.created|updated|closed|deleted` outbox events; the `projects` stream is ensured at startup. Commits `070b5cc`, `f37ef5c`.
- `Project.budget` follows `treasury.budget.approved` (`planned_cost`). Commit `ff9338b`.
- Utilisation from ERP timesheet hours. Commit `b9fff12`.
- `GET /tasks/trend` (created, completed, overdue at month end) and `GET /projects/metrics` (counts by status). Commits `ff9338b`, `8a87dd5`.

## Governance and reporting, sprint 7 (built 2026-11-17)

Done: status reports (auto-filled, RAG, draft and publish, history, PDF through the shared reports
module), sharing a report with the client in the portal with its notice (sprint 14 US-14.5), the
weekly email and WhatsApp digest with a tenant switch, and governance roles, the RACI matrix and the
decision log (`docs/api.md`, "Governance and reporting"). Still open:

- Activity reports and digital signing sheets (US-7.4), Excel export of a status report (US-7.3).
- The digest goes at 05:00 UTC for every tenant; a tenant time zone would move it to each tenant's
  own Monday morning.
- Governance notices: a decision waiting for an approver shows in their digest only; a direct notice
  when it is logged is the follow-up if teams ask for it.
- The WhatsApp templates of the report, digest and tender notices wait for the Meta sync.

## Tenders

Built 2026-11-17 (see `docs/api.md`, "Tenders"): sections and section review, submissions (online,
email and physical), the scored go/no-go decision and the evaluation summary, manual status moves,
the outcome, stored documents, list search and sort, `project.tender.*` events, and the conversion
of a won tender into a project with the team, documents, an optional template and a draft treasury
budget. The person-addressed tender notices (go/no-go to the committee and owner, section review to
the reviewer, the verdict to the assignee, won, lost and converted) were built on 2026-11-17 as
`project.tender.notice.*` with their notifications-api consumer. Still open:
- Sending the email submission from the system (today the team sends it and the submission records
  it). Source: sprint-1 US-1.10.
- Project charter and stakeholder register after a conversion. Source: sprint-2 US-2.2, US-2.3.
- Evaluation drafts, the per-area scores (financial, technical, resource, risk), SWOT and votes on
  the committee evaluation. Source: sprint-1 US-1.5.
- Compiling the approved sections into one PDF (today the compiled bid is uploaded). Source: sprint-1
  US-1.9.
- A "my sections" list across tenders for the assignee. Source: sprint-1 US-1.7.
- A trigram index for tender search once a tenant has thousands of tenders. Source: queries for
  growth.
- Meeting platform integrations. Source: sprint-1 US-1.4, sprint 9.

## Planning and collaboration

- @mentions in comments. Source: sprint-4. Now sprint 12.
- Attachment routes (the `attachment` table is unused) and document storage. Source: sprint-4, sprint-1. Now sprint 12.
- Real-time updates, as SSE through the shared events fan-out hub rather than raw WebSocket (multi-pod rule). Source: sprint-4. Now sprint 12.
- Task timers and signing sheets. Source: sprint-5. Now sprint 13, posting to ERP timesheets.
- Resource pool, allocation and capacity planning. Source: sprint-6. Now sprint 16 (workload).
- Governance hierarchy, decision logs and change control. Source: sprint-7. Risks and change requests now sprint 16.

## Integrations and later sprints

- Google Meet, Microsoft Teams and Zoom meeting creation. Source: sprint-1, sprint-9.
- Superset views and embedding. Deferred. Source: sprint-8, superset-integration.md.
- pgvector semantic search and embeddings (needs an embeddings route in marketflow-ai and a vector
  column), tender recommendations from past wins, predictive completion and overrun alerts. The AI
  assistant itself (drafts on prepaid AI credits) was built 2026-11-17, see `docs/api.md`. Source:
  sprint-1, sprint-10.
- AI follow ups (sprint 10): a Projects AI plan code if the owner wants AI tier-gated (today only
  `project_management` plus credits); wire the status summary into the status report editor
  (`POST /projects/{id}/ai/status-summary`); show the tenant's AI credit balance and a top up link
  next to the AI buttons (subscriptions-api `GET /credits`).

## Quality

- Tests: 23 `_test.go` files exist (handlers, router, financials, projects, QA, tasks, fieldcrypt, platform clients); the old "no tests" note was wrong. Still open: coverage on new code and DB-backed integration tests. Source: sprint-1 Testing, sprint-11.
- Swagger or OpenAPI docs (was wrongly ticked in sprint-1). Source: sprint-1.
- On 2026-11-16 GitHub reported 1 moderate Dependabot alert on the default branch (alert 24). It goes in the sprint 11 security pass with a dependency audit.
- Files over 400 lines to split: `services/tenders/service.go`, `handlers/qa.go`, `handlers/tender.go`. Source: sprint-11.

## Tender to cash (December 2026)

Source: [cash control and commerce backlog](https://github.com/Bengo-Hub/codevertex-private-docs/blob/main/shared-docs-internal/backlog/2026-12-cash-control-commerce-backlog.md) (private), raised from a client proposal in December 2026. Item numbers (C1, C2 ...) match that doc.

- [x] C14: Tender award records the LPO number, date and document link (outcome metadata and the `tender.won` event; the award dialog and card in projects-ui).
- [ ] C14: Guarantees (bid bond, performance, advance payment) live in a treasury guarantee register; the tender keeps only `guarantee_id`.
- [ ] C14: Retention on treasury invoices plus a retention receivable; government payment tracking (certificate number, approval stage, expected pay date).
- [ ] C14: Deliveries as treasury delivery notes with an inventory stock issue tagged with `project_id`; inspection through QA sessions on a milestone or delivery.
- [x] C14: Award and acceptance events already exist as `project.tender.won` and `project.milestone.approved`; treasury and inventory subscribe to these.
- [ ] C14: Contract margin view (contract value against budget and actuals, net of retention).
