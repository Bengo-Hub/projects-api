# Sprint 7: Governance & Reporting

**Status**: Built 2026-11-17 (waiting on the build and test run). Earlier: the project summary (grouped in SQL), EVM, the portfolio with red/amber/green health, task trend, project metrics, tender metrics and the QA PDF report; risks and change requests moved to sprint 16. Now also built: status reports with a PDF through the shared reports module, sharing a report with the client, the weekly WhatsApp and email digest, and US-7.1 governance (roles, RACI matrix, decision log), none of which existed in code before. Contract in `docs/api.md`, "Governance and reporting". See `docs/backlog.md` for what stays open.

## Progress (2026-11-17)

| Story | State | Where |
|---|---|---|
| US-7.1 | API built | `/projects/{id}/governance/roles`, `/projects/{id}/raci`, `/projects/{id}/decisions` (numbered log, approvals by named approvers, supersede); `projects.governance.view` and `.manage`; tables `project_governance_roles`, `project_raci_entries`, `project_decisions` |
| US-7.2 | Done in sprint 16 | Change requests with local approval |
| US-7.3 | Status report built; activity report open | `/projects/{id}/status-reports`: a report per project and period with RAG ratings (suggested from the schedule index, earned value health and pending scope changes), narrative, highlights, top risks, milestones, KPIs and a financial snapshot for readers with financial access; draft, publish, history, PDF through `github.com/Bengo-Hub/reports`. Scheduled distribution is the weekly digest (`project.digest.weekly`, email and WhatsApp through notifications-api, one per person per ISO week, tenant switch at `/settings/digest`). Excel export and the activity report stay open |
| US-7.4 | Open | Activity reports and digital signing sheets |

Decisions I took:
- Reports gate on `project_management`: subscriptions-api has no reports code for Projects, and every tier has it.
- A report's sections are snapshots taken when it is filled (and again on refresh while a draft), so a published report never changes.
- The money snapshot is taken and shown only with `projects.financials.view` on a plan with `budget_tracking`. A client sees it, with the cost rating, only when the project manager ticks include financials while sharing.
- The digest goes on Monday morning (05:00 UTC), claimed across pods like the recurring tasks job, and a `project_digest_sends` row per person and week makes it idempotent.

Tests: `internal/services/statusreports/statusreports_db_test.go` (auto-fill, edit, publish, freeze, share scoping, PDF), `internal/services/digest/digest_db_test.go` (per person, once per week, tenant switch), `internal/services/governance/governance_db_test.go`, `internal/http/router/reports_test.go` (gates).

**Duration**: 3 weeks  
**Sprint Goal**: Implement project governance, change control, and standard reporting.  
**Team Size**: x developers  
**Prerequisites**: Sprint 6 completed

---

## Sprint Objectives

1. Implement project governance hierarchy and decision logs
2. Develop a formal change control process
3. Create standard project reports (Status, Progress, Financial) and Activity Reports
4. Implement project dashboards and KPIs

---

## User Stories

### Epic 1: Governance & Change Control

#### US-7.1: Project Governance & RACI
**As a** project sponsor  
**I want to** define the governance structure and RACI matrix  
**So that** accountability is clearly defined

**Acceptance Criteria**:
- Define Steering Committee and other governance roles
- Create RACI matrix for project activities
- Log key project decisions with rationale and approvals

**Story Points**: 5  
**Tasks**:
- Create governance_role and decision_log entities
- Implement governance management APIs
- Create RACI matrix management APIs
- Implement decision log CRUD APIs

---

#### US-7.2: Change Request Management
**As a** project manager  
**I want to** manage project changes through a formal process  
**So that** scope, time, and cost impacts are evaluated

**Acceptance Criteria**:
- Create Change Requests (CRs) with impact analysis
- Approval workflow for CRs
- Approved CRs update project baselines

**Story Points**: 8  
**Tasks**:
- Create change_request entity
- Implement CR management and approval APIs
- Add logic to update project baselines upon CR approval

---

### Epic 2: Reporting & Activity Tracking

#### US-7.3: Standard Project & Activity Reports
**As a** stakeholder  
**I want to** generate standard project reports and detailed activity reports  
**So that** I can review project performance and granular team activities

**Acceptance Criteria**:
- Support for: Status Report, Progress Report, Budget Report, and Activity Reports
- Export to PDF and Excel
- Scheduled report distribution via email
- Activity reports show granular task-level updates and team contributions

**Story Points**: 8  
**Tasks**:
- Implement report data aggregation logic for status and activity reports
- Integrate with PDF/Excel generation libraries
- Implement scheduled report background jobs
---

### Epic 3: Activity Reporting & Signing Sheets

#### US-7.4: Activity Reports & Digital Signing Sheets
**As a** project coordinator  
**I want to** submit detailed activity reports and capture participant signatures  
**So that** I can document the outcomes of workshops and site visits for compliance and audit.

**Acceptance Criteria**:
- Submit activity reports with title, description, and status
- Multi-stage approval workflow for activity reports (Reviewer -> Approver)
- Capture digital signing sheets for participants (Name, Org, Designation, Signature)
- Link signing sheets to specific activities

**Story Points**: 8  
**Tasks**:
- Create `activity_reports`, `activity_report_reviews`, and `activity_signing_sheets` entities
- Implement Activity Report submission and review APIs
- Implement Digital Signing Sheet capture APIs (with signature image storage)
- Add logic to link signing sheets to activity reports for audit trails
