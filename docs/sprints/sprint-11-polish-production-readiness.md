# Sprint 11: Polish & Production Readiness

**Status**: Partially done (verified against code 2026-11-16). Done: tender metrics, pagination caps, summary queries in SQL, the tenant header check, and 23 test files. The rest of the hardening moved to sprint 0b. Open here: coverage on new code, splitting `services/tenders/service.go`, `handlers/qa.go` and `handlers/tender.go`, swagger, and a security review of the new routes.

## Security review (2026-11-18)

I ran a read-only review of projects-api, projects-ui and the calendar and tender branches: no
critical or high finding and no cross-tenant path. Fixed with the sprint 7 and 10 release:

- M1: an `Accept: text/event-stream` header on any GET skipped the per-IP limit and the 30 second
  timeout. Only `/stream` routes may stream now (`router.streamOnlyOnStreamRoutes`).
- M2: QA invitee SSO access needs an email auth-api has verified for the user, like the portal.
- M3: an invite sends only the global roles staff, manager or viewer to auth-api (allow-list).
- M4: a tender meeting link must be https (API and UI), so no `javascript:` link reaches "Join".
- M5: AI drafts run one model call per request key: a second call with the key while it runs is
  409 `ai_request_in_progress`, and a key reused after its answer expired is 409
  `ai_request_key_used`.
- Dependabot: go-chi/chi v5.3.2 to v5.4.0 (projects-api never calls the affected
  `ClientIPFromXFF`). The 15 projects-ui alerts are stale: every installed version is outside the
  vulnerable ranges.

Still open: M6 calendar connections are not dropped when a person is deactivated or leaves a
project (fixed with the calendars branch); M7 projects-ui has no CSP or security headers, keeps
tokens in localStorage and proxies any image host; L1 require `QA_HASH_KEY` in production; L2
committee evaluations visible to every `tenders.view` holder (tender leftovers branch); L3
`/readyz` shows dependency error text and `/metrics` is public; L4 treasury and ERP 4xx text is
passed through; L5 `api.exe` and `migrate.exe` are tracked in git; L6 a cross-project task id
existence check through dependencies; L7 project-wide comment and activity lists are not narrowed
for a custom role with only `tasks.view_own`. Confirmed with auth-api: its S2S member route merges
roles for a service caller (never replaces them) and refuses admin, owner and superuser grants;
projects now also sends `merge_roles: true` so an invite stays add-only if that default changes.

**Duration**: 2 weeks  
**Sprint Goal**: Finalize the system for production use, optimize performance, and ensure security compliance.  
**Team Size**: x developers  
**Prerequisites**: Sprint 10 completed

---

## Sprint Objectives

1. Perform comprehensive performance tuning and database optimization
2. Conduct a final security audit and hardening
3. Finalize all user and technical documentation
4. Conduct User Acceptance Testing (UAT) and fix critical bugs
5. Prepare for production deployment and monitoring

---

## User Stories

### Epic 1: Performance & Security

#### US-11.1: System Performance Tuning
**As a** system administrator  
**I want to** ensure the system handles enterprise-scale load with low latency  
**So that** users have a responsive experience

**Acceptance Criteria**:
- p95 API response time < 200ms
- Database queries optimized with appropriate indexes
- Caching strategy implemented for hot data (Redis)

**Story Points**: 8  
**Tasks**:
- Conduct load testing and identify bottlenecks
- Optimize slow database queries
- Implement Redis caching for frequently accessed project data
- Configure CDN for static assets and document previews

---

#### US-11.2: Security Hardening
**As a** security officer  
**I want to** ensure the system is protected against common vulnerabilities  
**So that** organizational data remains secure

**Acceptance Criteria**:
- No high or medium severity vulnerabilities in the final scan
- Comprehensive audit logging for all sensitive actions
- Encryption at rest for sensitive documents and data

**Story Points**: 8  
**Tasks**:
- Perform final penetration testing and vulnerability scanning
- Implement comprehensive audit logging
- Ensure TLS is enforced for all communications
- Review and harden RBAC configurations

---

### Epic 2: Readiness & Documentation

#### US-11.3: Final Documentation & UAT
**As a** user  
**I want to** have clear guides and a bug-free system  
**So that** I can use the Projects Service effectively

**Acceptance Criteria**:
- Complete user manuals and API documentation (Swagger)
- All critical and high-priority bugs from UAT are resolved
- Operational runbooks for system maintenance

**Story Points**: 5  
**Tasks**:
- Finalize Swagger/OpenAPI documentation
- Create user guides and video tutorials
- Conduct final UAT session with stakeholders
- Prepare production deployment plan and monitoring dashboards
