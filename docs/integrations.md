# Projects Service - Integration Guide

## Overview

This document provides detailed integration information for all external services and systems integrated with the Projects service, including internal Codevertex microservices and external third-party services.

---

## Table of Contents

1. [Internal Codevertex Service Integrations](#internal-codevertex-service-integrations)
2. [External Third-Party Integrations](#external-third-party-integrations)
3. [Integration Patterns](#integration-patterns)
4. [Two-Tier Configuration Management](#two-tier-configuration-management)
5. [Event-Driven Architecture](#event-driven-architecture)
6. [Integration Security](#integration-security)
7. [Error Handling & Resilience](#error-handling--resilience)

---

## Internal Codevertex Service Integrations

### Auth Service

**Integration Type**: OAuth2/OIDC + Events + REST

**Use Cases**:
- User authentication and authorization
- JWT token validation
- User identity synchronization
- Tenant/outlet discovery

**Architecture**:
- Uses `shared/auth-client` v0.1.0 library for JWT validation
- All protected `/v1/{tenant}` routes require valid Bearer tokens
- Local user table synced with auth-service (app-specific data only)

**REST API Usage**:
- `GET /api/v1/users/{id}` - Get user details (for identity sync)
- `GET /api/v1/tenants/{id}` - Get tenant details
- `GET /api/v1/tenants/by-slug/{slug}` - Get tenant by slug
- JWT validation on each request using JWKS

**Events Consumed**:
- `auth.user.created` - Create local user with app-specific defaults
- `auth.user.updated` - Update local user identity fields
- `auth.user.deactivated` - Deactivate local user
- `auth.tenant.created` - Initialize tenant in projects system
- `auth.tenant.updated` - Update tenant metadata
- `auth.user.signature_updated` (2026-12-14) - `platform/signatures.SubscribeInvalidation` drops
  the user's cached signature metadata on every pod (plain core NATS subscription, not a queue
  group, because each pod holds its own cache); fixed copies on approvals are never touched

**Saved signatures (2026-12-14)**:
- `GET {AUTH_SERVICE_URL}/api/v1/s2s/users/{user_id}/signature?tenant_id=` (`X-API-Key:
  INTERNAL_SERVICE_KEY`) through the shared auth-client `SignatureClient` (v0.21.0): the
  approver's saved signature when a change request or tender section is approved, and for older
  approvals when the change request PDF renders. Metadata is cached 5 minutes, the image by
  version in memory. See "Approver signatures" in architecture.md.

**Data Synchronization**:
- User data cached locally in `users` table
- Sync triggered by auth events
- Fallback to API call if user not in cache
- Refresh stale data (older than 24 hours)

**Role sync to the SSO (2026-12-03)**:
- At every start, in the background, `internal/rolesync` pushes the system roles to
  `POST {AUTH_SERVICE_URL}/api/v1/s2s/roles/sync` (`X-API-Key: INTERNAL_SERVICE_KEY`) as one
  complete catalogue, scope `projects`, with each role's permission codes.
- SSO codes (`rbac.SSOCatalogue`): `projects_admin`, `project_manager`, `projects_member`,
  `projects_viewer`, and `client` flagged as a customer role. `member` and `viewer` are core roles in
  auth, hence the prefix. `rbac.MapGlobalRoles` maps each code back; the highest ranked role wins
  and a staff role always beats `client`.
- Failures retry with exponential backoff and jitter (6 attempts, 15 s per call, delays capped at
  2 minutes), then give up with an error log; startup never waits.
- A tenant's custom roles and customised copies stay in projects: auth role codes are global. The
  system roles change only with a deploy, so the startup push keeps auth current.
- `GET /api/v1/{tenant}/rbac/roles/unused` (rbac.manage) is a read-only clean-up report of the
  tenant's own roles nobody holds. Default roles are never listed and nothing is deleted.

### Treasury App

> **Status (verified 2026-10-16): integrated.** Treasury owns all budgets. projects-api's treasury client (X-API-Key) reads `GET /s2s/{tenant}/budgets/projects/financials?ids=` in one batch per page and computes earned value from task estimates and progress; it creates, edits and submits project budgets in treasury over S2S acting as the user (`X-User-ID`), and reads `GET /s2s/{tenant}/cost-centers` for the project cost-centre picker. projects-api publishes `project.created|updated|closed|deleted`; treasury closes a closed project's budgets and releases its commitments. `Project.budget` follows `treasury.budget.approved` (`planned_cost`). The client contact comes from marketflow (`GET /api/v1/internal/contacts/search`, X-API-Key). Workflow detail: `finance-service/treasury-api/docs/budgets-and-planning.md`. The design below predates this and is kept for history.

**Integration Type**: REST API + Events (NATS)

**Use Cases**:
- Budget submission and approval
- Voucher creation for payments
- Expense recording
- Payment tracking
- Cost allocation

**REST API Usage**:
- `POST /api/v1/budgets` - Submit budget for approval
- `GET /api/v1/budgets/{id}` - Get budget status
- `POST /api/v1/vouchers` - Create payment voucher
- `GET /api/v1/vouchers/{id}` - Get voucher status
- `POST /api/v1/expenses` - Record expense
- `GET /api/v1/cost-centers` - Get cost centers
- `POST /api/v1/payments` - Initiate payment

**Events Published**:
- `projects.voucher.created` - Voucher raised from project
- `projects.budget.submitted` - Project budget submitted for approval
- `projects.expense.recorded` - Project expense recorded

**Events Consumed**:
- `treasury.payment.completed` - Payment processed successfully
- `treasury.payment.failed` - Payment failed
- `treasury.budget.approved` - Budget approved by finance
- `treasury.budget.rejected` - Budget rejected
- `treasury.voucher.approved` - Voucher approved

### Marketflow CRM

A project keeps its client as a CRM contact id in its metadata (`crm_contact_id`). When a person asks to be erased, marketflow needs to know whether projects still links that contact before it deletes it, so projects answers `GET /api/v1/s2s/{tenant}/crm-links/{contactID}` with `{"referenced": true}` or `{"referenced": false}`. The call carries the shared service key in the `X-API-Key` header (the same `INTERNAL_SERVICE_KEY` the other service-to-service routes use); a missing or wrong key gets 401, and the route is not mounted at all when the service has no key set. The `{tenant}` segment may be the tenant UUID or its slug. Projects has no tenant table of its own, so a UUID is accepted as given and a slug is resolved through auth-api; a slug auth-api does not know gets 404. The contact id is matched in every tenant, because CRM contact ids are random and unique, so a match anywhere is the same person and a tenant mismatch can only make the answer "referenced", which keeps the contact. A contact id that is not a UUID gets 400, and a failed database read gets 500, never "not referenced". The answer is only the flag: no project names, ids or client details are returned, and logs carry ids only. Marketflow reaches projects at `projects-api.projects.svc.cluster.local:4000`.

Projects also keeps a copy of the client's name in the metadata (`crm_contact_name`) so project lists need no CRM call, and clears it when the person is erased or deleted in the CRM. It listens to `crm.contact.deleted` and `crm.contact.updated`, which marketflow publishes with ids only:
- **Deleted.** `crm_contact_id` and `crm_contact_name` are removed from every project that names the contact, in any tenant. The rest of the metadata stays.
- **Updated.** The event does not say why the contact changed, so when a project still holds a name for the contact, projects reads the contact back from marketflow (`GET /api/v1/internal/contacts/{id}`, in the event's tenant). If marketflow now holds it as erased (first name "Erased" and no last name, email or phone, which is the minimal record marketflow keeps after an erasure) the copied name is removed from every project that names it, and the link stays so the project still points at the contact. Any other edit changes nothing here: projects does not refresh the name on an ordinary rename. A contact marketflow no longer knows changes nothing either, since its delete event unlinks it.
- **Retries.** When the database or marketflow cannot answer, the event is redelivered after 30 seconds, up to five deliveries. Both handlers are idempotent: a repeat delivery finds nothing left to change and makes no CRM call. On first start the consumer replays what is still in the stream (three days), so a recent erasure is applied too.
- Projects are matched on the canonical lower-case contact id, like the link check. Logs carry tenant and contact ids and a project count only.

### Notifications Service

**Integration Type**: Events (NATS) + REST API

**Use Cases**:
- Task assignment notifications
- Deadline reminders
- Status change notifications
- Comment mentions
- Document upload notifications
- Meeting scheduling
- Budget threshold alerts
- Milestone completion notifications

**REST API Usage**:
- `POST /v1/{tenantId}/notifications/messages` - Send notification

**Events Published**:
- `projects.notification.send` - Generic notification request
- `projects.task.assigned` - Task assigned to user
- `projects.deadline.approaching` - Deadline reminder
- `projects.status.changed` - Status changed
- `projects.comment.mentioned` - User mentioned in comment
- `projects.document.uploaded` - Document uploaded
- `projects.meeting.scheduled` - Meeting scheduled
- `projects.budget.threshold` - Budget threshold exceeded
- `projects.milestone.completed` - Milestone completed

**Notification Preferences**:
- Users configure notification preferences
- Store preferences in projects service
- Filter events based on user preferences before publishing

### Logistics Service

**Integration Type**: REST API + Events (NATS)

**Use Cases**:
- Project deliveries
- Resource transportation
- Site logistics
- Proof of delivery

**REST API Usage**:
- `POST /v1/{tenant}/tasks` - Create delivery task
- `GET /v1/{tenant}/tasks/{id}` - Get delivery status
- `POST /v1/{tenant}/vehicles/reserve` - Reserve vehicle
- `GET /v1/{tenant}/deliveries/{id}/proof` - Get proof of delivery

**Events Published**:
- `projects.delivery.requested` - Delivery request created
- `projects.resource.transport` - Resource transport needed

**Events Consumed**:
- `logistics.delivery.completed` - Delivery completed
- `logistics.delivery.failed` - Delivery failed

### Inventory Service

**Integration Type**: REST API + Events (NATS)

**Use Cases**:
- Material requisition
- Equipment allocation
- Stock tracking

**REST API Usage**:
- `POST /v1/{tenant}/inventory/requisitions` - Create material requisition
- `GET /v1/{tenant}/inventory/equipment/available` - Check equipment availability
- `POST /v1/{tenant}/inventory/equipment/reserve` - Reserve equipment
- `GET /v1/{tenant}/inventory/stock/{item}` - Check stock levels

**Events Published**:
- `projects.material.requested` - Material requisition created
- `projects.equipment.needed` - Equipment allocation request

**Events Consumed**:
- `inventory.requisition.fulfilled` - Requisition fulfilled
- `inventory.equipment.allocated` - Equipment allocated
- `inventory.stock.low` - Stock level low (affects project planning)

### IoT Service

**Integration Type**: Events (NATS)

**Use Cases**:
- Site monitoring
- Equipment telemetry
- Environmental data
- Security alerts

**Events Consumed**:
- `iot.device.telemetry` - Device telemetry data
- `iot.alert.triggered` - Alert triggered (temperature, security)
- `iot.device.offline` - Device went offline

---

## External Third-Party Integrations

### Google Workspace

#### Google Drive

**Purpose**: File storage and document collaboration

**Configuration** (Tier 1):
- OAuth Client ID: Stored encrypted at rest
- OAuth Client Secret: Stored encrypted at rest
- Refresh Token: Stored encrypted at rest

**Use Cases**:
- Store tender documents in Google Drive
- Collaborative editing of project documents
- Share files with team members
- Sync project files from Drive to S3

**API Endpoints**:
- Files API for upload/download
- Permissions API for sharing
- Webhooks for file change notifications

#### Google Meet

**Purpose**: Video conferencing for meetings

**Configuration** (Tier 1):
- OAuth credentials: Stored encrypted

**Use Cases**:
- Create meeting links for tender evaluation
- Schedule project meetings
- Automatic calendar invites

### Microsoft 365

#### OneDrive

**Purpose**: File storage and collaboration

**Configuration** (Tier 1):
- OAuth credentials: Stored encrypted

**Use Cases**: Similar to Google Drive

#### Microsoft Teams

**Purpose**: Team collaboration, meetings, chat

**Configuration** (Tier 1):
- OAuth credentials: Stored encrypted

**Use Cases**:
- Create Teams meetings
- Post project updates to Teams channels
- Team chat integration

### Slack

**Purpose**: Team communication, notifications, bot commands

**Configuration** (Tier 1):
- OAuth credentials: Stored encrypted
- Webhook signing secret: Stored encrypted

**Use Cases**:
- Post project updates to Slack channels
- Send task notifications
- Slack bot for project queries
- Slash commands for quick actions

### Jira

**Purpose**: Development task sync, issue tracking

**Configuration** (Tier 1):
- API Token: Stored encrypted
- Webhook Secret: Stored encrypted

**Use Cases**:
- Bi-directional sync of development tasks
- Link Jira issues to project tasks
- Webhook for issue updates
- Status sync

### GitHub/GitLab

**Purpose**: Link code repositories, track commits, pull requests

**Configuration** (Tier 1):
- Personal Access Token: Stored encrypted
- Webhook Secret: Stored encrypted

**Use Cases**:
- Link repositories to projects
- Show commit activity in project feed
- Webhook for push notifications
- Link commits to tasks

### Zoho Meet

**Purpose**: Video conferencing alternative

**Configuration** (Tier 1):
- OAuth credentials: Stored encrypted

**Use Cases**: Similar to Google Meet

---

## Integration Patterns

### 1. REST API Pattern (Synchronous)

**Use Case**: Real-time data retrieval, operations requiring immediate response

**Implementation**:
- HTTP client with retry logic
- Circuit breaker pattern
- Request timeout (5 seconds default)
- Idempotency keys for mutations

**When to Use**:
- Fetching user/employee data
- Creating vouchers in treasury
- Retrieving client information from CRM
- Operations requiring immediate feedback

### 2. Event-Driven Pattern (Asynchronous)

**Use Case**: Asynchronous, decoupled communication for non-blocking operations

**Transport**: NATS JetStream

**Flow**:
1. Service publishes event to NATS
2. Subscriber services consume event
3. Process event and update local state
4. Publish response events if needed

**Reliability**:
- At-least-once delivery
- Event deduplication via event_id
- Retry on failure
- Dead letter queue for failed events

**When to Use**:
- Notifications
- Audit logging
- User synchronization
- Non-critical updates that can tolerate eventual consistency

### 3. Webhook Pattern (Callbacks)

**Use Case**: Receiving notifications from external systems

**Implementation**:
- Webhook endpoints in projects service
- Signature verification (HMAC-SHA256)
- Retry logic for failed deliveries
- Idempotency handling

**When to Use**:
- GitHub/GitLab commit notifications
- Jira issue updates
- Google Drive file changes
- External calendar updates

---

## Two-Tier Configuration Management

### Tier 1: Developer/Superuser Configuration

**Visibility**: Only developers and superusers

**Configuration Items**:
- OAuth client IDs and secrets (Google, Microsoft, Slack)
- API tokens (Jira, GitHub, GitLab)
- Webhook signing secrets
- Database credentials
- Encryption keys

**Storage**:
- Encrypted at rest in database (AES-256-GCM)
- K8s secrets for runtime
- Vault for production secrets

**Management**:
- Admin API endpoints (superuser only)
- Key rotation every 90 days

### Tier 2: Business User Configuration

**Visibility**: Normal system users (tenant admins)

**Configuration Items**:
- Integration enable/disable toggles
- Notification preferences
- Default meeting provider (Google Meet, Teams, Zoho Meet)
- File storage preferences (Drive, OneDrive)

**Storage**:
- Plain text in database (non-sensitive)
- Tenant-specific configuration tables

---

## Event-Driven Architecture

### Event Catalog

#### Outbound Events (Published by Projects Service)

**projects.project.created**
```json
{
  "event_id": "uuid",
  "event_type": "projects.project.created",
  "tenant_id": "tenant-uuid",
  "timestamp": "2024-12-05T10:30:00Z",
  "data": {
    "project_id": "project-uuid",
    "project_name": "Project Name",
    "manager_id": "user-uuid",
    "client_id": "client-uuid"
  }
}
```

**projects.tender.awarded**
```json
{
  "event_id": "uuid",
  "event_type": "projects.tender.awarded",
  "tenant_id": "tenant-uuid",
  "timestamp": "2024-12-05T10:30:00Z",
  "data": {
    "tender_id": "tender-uuid",
    "project_id": "project-uuid",
    "award_value": 500000.00
  }
}
```

#### Inbound Events (Consumed by Projects Service)

**treasury.budget.approved**
```json
{
  "event_id": "uuid",
  "event_type": "treasury.budget.approved",
  "tenant_id": "tenant-uuid",
  "timestamp": "2024-12-05T10:30:00Z",
  "data": {
    "budget_id": "budget-uuid",
    "project_id": "project-uuid",
    "approved_amount": 100000.00
  }
}
```

**crm.contact.updated and crm.contact.deleted** (marketflow, ids only)

`crm.contact.updated` carries `{"contact_id", "fields"}` and `crm.contact.deleted` carries `{"contact_id"}`, with the tenant on the envelope. `internal/services/crmsync` handles both (durables `projects-crm-contact-updated` and `projects-crm-contact-deleted` on the stream that holds `crm.>`, five deliveries, 30 seconds between retries). See "Marketflow CRM" above for what each one does.

---

## Integration Security

### Authentication

**JWT Tokens**:
- Validated via `shared/auth-client` library
- JWKS from auth-service
- Token claims include tenant_id for scoping

**OAuth 2.0**:
- Tokens stored encrypted at rest
- Automatic token refresh before expiry
- Token rotation every 90 days

**API Keys** (Service-to-Service):
- Stored in K8s secrets
- Rotated quarterly

### Authorization

**Tenant Isolation**:
- All requests scoped by tenant_id
- Provider credentials isolated per tenant
- Data isolation enforced at database level

### Secrets Management

**Encryption**:
- Secrets encrypted at rest (AES-256-GCM)
- Decrypted only when used
- Key rotation every 90 days

**Storage**:
- OAuth tokens: Encrypted in database
- API keys: K8s secrets or Vault
- Webhook secrets: Encrypted in database

### Webhook Security

**Signature Verification**:
- HMAC-SHA256 signatures
- Secret shared via K8s secret
- Timestamp validation (5-minute window)
- Nonce validation (prevent replay attacks)

---

## Error Handling & Resilience

### Retry Policies

**Exponential Backoff**:
- Initial delay: 1 second
- Max delay: 30 seconds
- Max retries: 3

### Circuit Breaker

**Implementation**:
- Opens after 5 consecutive failures
- Half-open after 60 seconds
- Closes on successful request

### Graceful Degradation

**Fallback Strategies**:
- Use cached data if external service unavailable
- Return basic/default data if both service and cache fail
- Log warnings for monitoring
- Alert operations team

### Monitoring

**Metrics**:
- API call latency (p50, p95, p99)
- API call success/failure rates
- Event publishing success rates
- Integration health status

**Alerts**:
- High failure rate (>5%)
- Service unavailability
- Event delivery failures
- Circuit breaker opened

---

## References

- [Auth Service Integration](../auth-service/auth-service/docs/integrations.md)
- [Treasury App Integration](../finance-service/treasury-api/docs/integrations.md)
- [Logistics Service Integration](../logistics-service/logistics-api/docs/integrations.md)
- [Notifications Service Integration](../notifications-service/notifications-api/docs/integrations.md)
