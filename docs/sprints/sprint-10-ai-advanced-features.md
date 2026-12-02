# Sprint 10: AI & Advanced Features

**Status**: AI assistant built 2026-11-17 (API and UI); semantic search with pgvector, tender recommendations and predictive alerts not built. See "Built 2026-11-17" at the end and `docs/api.md`, "AI assistant".

**Duration**: 3 weeks  
**Sprint Goal**: Implement AI-powered features using pgvector and predictive analytics.  
**Team Size**: x developers  
**Prerequisites**: Sprint 9 completed

---

## Sprint Objectives

1. Implement semantic search for tenders and projects using pgvector
2. Develop AI-powered tender recommendations
3. Implement predictive analytics for project timelines and budgets
4. Develop an AI assistant for project management tasks

---

## User Stories

### Epic 1: Semantic Search & Recommendations

#### US-10.1: Semantic Search for Tenders
**As a** business development officer  
**I want to** search for tenders using natural language  
**So that** I can find relevant opportunities even without exact keyword matches

**Acceptance Criteria**:
- Search tenders by meaning/context using embeddings
- High-performance vector search using pgvector
- Support for filtering semantic search results by metadata

**Story Points**: 8  
**Tasks**:
- Implement embedding generation service (integration with OpenAI/local model)
- Configure pgvector indexes for tender and project descriptions
- Create semantic search API endpoints
- Implement hybrid search (keyword + semantic)

---

#### US-10.2: AI Tender Recommendations
**As a** business development manager  
**I want to** receive recommendations for tenders based on our past success  
**So that** we can focus on opportunities with the highest win probability

**Acceptance Criteria**:
- Recommendations based on similarity to previously won tenders
- Scoring of tenders based on organizational capabilities and history

**Story Points**: 8  
**Tasks**:
- Implement recommendation engine using vector similarity
- Create recommendation API
- Add feedback loop to improve recommendations over time

---

### Epic 2: Predictive Analytics

#### US-10.3: Project Health Prediction
**As a** project manager  
**I want to** receive early warnings about potential project delays or budget overruns  
**So that** I can take corrective action proactively

**Acceptance Criteria**:
- AI-driven prediction of project completion date
- Budget overrun probability analysis
- Identification of high-risk tasks based on historical data

**Story Points**: 13  
**Tasks**:
- Implement data aggregation for predictive models
- Develop basic predictive algorithms (or integrate with ML service)
- Create project health dashboard with AI insights
- Implement automated risk alerts

---

## Built 2026-11-17

I built the practical part for service firms first, on the fleet's existing AI path, with no new
provider integration:

- **Models through marketflow-ai.** Every call goes to marketflow-ai's generic task route
  (`/api/v1/agent/run`, no tools, not billable there), the route ticketing-api already uses.
  marketflow-ai picks the model from its provider settings and live model lists, so projects-api
  names no model. It also fences the data, masks emails and phone numbers and returns review notes.
- **Prepaid AI credits only.** Each answer spends AI credits from the tenant's subscriptions-api
  wallet (`ai_credits`): checked before the model runs, spent once after a usable answer, keyed so a
  retry is free. A provider failure spends nothing. Only the platform owner's tenant is free. No
  balance lives in projects-api.
- **Drafts only.** Task breakdown from a brief (optionally under a parent task), status summary
  (health, summary, accomplishments, next steps, issues), risk suggestions, effort estimates and
  smart search over the caller's projects and tenders. Nothing is written until the person accepts
  a draft through the ordinary task and risk routes.
- **Status report helper.** `POST /projects/{id}/ai/status-summary` answers in the shape of a status
  report narrative, so the sprint 7 report editor can prefill a draft from it later. I did not touch
  the status reports code.
- **Access.** New codes `projects.ai.add` (project manager, member) and `projects.ai.view` (admin,
  the usage log). Each route also needs the permission of what the draft becomes and applies
  membership scoping. Plan gate: `project_management`, because subscriptions-api has no Projects AI
  code; the credits are the real gate.
- **Privacy.** Only the fields a feature needs, never client contacts; the budget only for a caller
  with `projects.financials.view` on `budget_tracking`; tenders in search only with
  `projects.tenders.view`.
- **Usage log.** `ai_usages` keeps feature, outcome, tokens and credits per request (no prompt or
  answer text); `GET /ai/usage` totals it per feature.

US-10.4 (AI assistant for project tasks) is covered by the five helpers. Not built:

- US-10.1 semantic search with pgvector and embeddings: needs an embeddings route in marketflow-ai
  and a vector column. Smart search ranks keyword and recent candidates with the model instead.
- US-10.2 tender recommendations from past wins.
- US-10.3 predictive completion dates, budget overrun probability, automated risk alerts and a
  health dashboard. Risk suggestions and the status summary's health are on demand only.
