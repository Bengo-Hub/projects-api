# projects-api: API reference

Routes live in `internal/http/router/router.go` and the handlers under `internal/http/handlers`.
Auth follows `shared-docs/docs/architecture/trinity-authorization-pattern.md` and
`sso-integration-guide.md`.

## Access (sprint 0b, 2026-11-16)

Every tenant route runs: JWKS or service key auth, the tenant guard, subscription enforcement on
mutations, just-in-time user provisioning, then the route's permission check.

- **Permissions are local to this service.** The auth-api token carries only `auth.*` codes and
  global roles. The registry is `internal/modules/rbac/permissions.go`: codes are
  `projects.{module}.{action}`, with modules projects, tasks, milestones, members, comments,
  tenders, financials, time, portal, qa and rbac. A module's `manage` implies its other actions,
  `view`/`change`/`delete` imply their `_own` forms, and `qa.run` implies `qa.view`.
- **Roles.** System roles are projects_admin, project_manager, member, viewer and client
  (`roles.go`). A user's first request creates them locally with a role mapped from the global
  role: superuser, admin or owner become projects_admin; manager or staff become member; anyone
  else becomes viewer. The automatic role follows later changes to the global role. A role an
  admin assigns replaces it and sticks. Superuser and platform owner skip permission checks, but
  never plan gating. Since sprint 17 a tenant may customise the default roles and add its own
  (see "Team, roles and access" below).
- **Membership.** Without `projects.projects.manage`, a user reaches only projects they own or
  belong to; any other project answers 404. With `tasks.view_own` only, a user sees only tasks
  assigned to them.
- **S2S.** Service-key calls take the tenant from the path. `X-Tenant-ID` is ignored.
- **Lookups.** `GET /lookups/contacts` (marketflow contact search over S2S, `?q=` and `?limit=` up
  to 50, `{data: [{id, name, detail}]}`) needs `projects.add`, `projects.change` or `portal.manage`,
  since it feeds both the project form and the client invite. `GET /lookups/cost-centers` needs
  `projects.add` or `projects.change`. 502 when the other service cannot be reached.
- **CORS.** Allowed origins can read `X-QA-Access`, `X-Client-Invites` and the shared standard
  exposed headers (httpware `StandardCORS`).

### Team, roles and access (sprint 17, 2026-11-17)

I manage a firm's team and roles inside projects, with treasury as the model (shared-docs trinity
pattern). People are invited here through auth-api's tenant member route, not in the accounts site.
There are no per person permission overrides and no idle logout.

- **Admin tier.** Changing a role (create, copy, rename, permissions, delete), revoking a role and
  changing a person's status need admin tier on top of `projects.rbac.manage`: a platform owner, a
  superuser or admin of the organisation (global roles), or a holder of `projects_admin`. Anyone
  else gets 403 `{"code": "admin_required"}`.
- **Grant ceiling.** Giving a role (`POST /rbac/users/{id}/roles`, and the invite) is refused with
  403 `{"code": "grant_refused"}` when the role holds a permission the caller does not (after
  implication), when it is `projects_admin` or carries `projects.projects.manage` (which lifts
  membership scoping) and the caller is not admin tier. The `client` role is never given here (409):
  only the client portal sign-in gives it.
- **Copy on write.** The default roles stay global. The first edit of one (permissions, name or
  description) makes this tenant's copy with the same code and moves this tenant's holders to it in
  the same transaction, so the change reaches them at once and nobody else. The copy has a new id;
  the UI selects roles by code. Sign-in resolves a code to the tenant's copy first, so a customised
  default role is never added back beside the copy. `projects_admin` and `client` are read only.
- **Custom roles.** Codes match `^[a-z][a-z0-9_]{1,49}$` (made from the name when not given) and
  never shadow an existing code. Every permission code must be in the registry (422 otherwise), and
  `projects.portal.view` never sits beside a staff code (422). A role is deleted only when no active
  person still holds it (409); assignments that ended go with it. A default role cannot be deleted
  (409); deleting a tenant copy returns the tenant to the default.
- **Guard rails.** Nobody changes their own roles (400) or status (409). A permission edit that would
  leave the caller without `projects.rbac.manage` is refused (409). The last active holder of
  `projects_admin` can be neither deactivated nor lose the role (409).
- **Deactivation.** An inactive person keeps their roles but resolves to no permissions; sign-in
  never reactivates them. Their permission cache key is cleared at once. Every role permission
  change, copy or delete clears the tenant's whole cache (`projects:rbac:{tenant}:*`).
- **Sign-in.** JIT provisioning runs only when the token allows the projects service
  (`user_services`; no claim means every service). `GET /auth/me` answers 503
  `{"code": "permissions_unavailable"}` when the permissions cannot be read, never an empty profile.
- **Audit.** `rbac_audit_logs` records role.created, role.cloned, role.customized, role.updated,
  role.deleted, role.permissions_updated (before and after), role.assigned, role.revoked,
  user.invited, user.deactivated and user.reactivated, with the actor, their email and address.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/api/v1/{tenant}/auth/me` | signed in | `{user_id, email, name, tenant_id, global_roles[], service_role, roles[], permissions[], is_platform_owner}`. The UI calls it after SSO `/auth/me` and gates on `permissions`. 503 `permissions_unavailable` when they cannot be read. |
| GET | `/api/v1/{tenant}/people` | `members.manage`, `rbac.manage` or `tenders.manage` | Staff for pickers (never portal clients, never inactive people), `?search=` name or email, paged `{data: [{user_id, name, email}], total, limit, page, hasMore}`. `tenders.manage` is there for the tender committee picker: the committee routes need it and `project_manager` does not hold it. |
| GET | `/rbac/roles` | `rbac.manage` | `{data: [{id, code, name, description, is_system_role, scope: global\|tenant, is_customized, permissions[], holders}]}`. Holders count active people whose role has not ended. A tenant copy replaces its default in the list. |
| POST | `/rbac/roles` | admin tier | `{name, role_code?, description?, permission_codes[]}`, 201 with the role |
| POST | `/rbac/roles/{id}/clone` | admin tier | `{name, role_code?, description?}`: a new tenant role with the source's permissions, 201 |
| PATCH | `/rbac/roles/{id}` | admin tier | `{name?, description?}`; a default role is copied first |
| GET | `/rbac/roles/{id}/permissions` | `rbac.manage` | `{permission_codes[]}` |
| PUT | `/rbac/roles/{id}/permissions` | admin tier | `{permission_codes[]}` (required; `[]` empties the role). Answers the role holding them, a new id on the first edit of a default role. |
| DELETE | `/rbac/roles/{id}` | admin tier | 204; 409 for a default role or one still held |
| GET | `/rbac/permissions` | `rbac.manage` | The registry, each `{code, name, module, action, implied_by[]}` |
| GET | `/rbac/users` | `rbac.manage` | `?search=&page=&limit=` (limit up to 500, 50 by default), paged `{data: [{user_id, email, name, status, deactivated_at, last_seen_at, roles: [code], assignments: [{role_id, role_code, name, assigned_at, expires_at, expired, automatic}]}], total, limit, page, hasMore}`. `roles` lists only roles that still grant access. |
| GET | `/rbac/users/{authUserID}` | `rbac.manage` | One person as above plus `permissions[]` (effective) |
| POST | `/rbac/users/{authUserID}/roles` | `rbac.manage` and the grant ceiling | `{role_code, expires_at?}` (RFC 3339, in the future, else 422). Giving a held role renews it with the new end date. 204. |
| DELETE | `/rbac/users/{authUserID}/roles/{roleCode}` | admin tier | 204. A person left with no role gets their automatic role back on their next request. |
| PATCH | `/rbac/users/{authUserID}` | admin tier | `{status: active\|inactive}`; answers the person |
| GET | `/rbac/audit-logs` | `rbac.manage` | Paged, newest first: `{id, tenant_id, actor_user_id, actor_email, action, resource_type, resource_id, changes, ip_address, created_at}` |
| POST | `/api/v1/{tenant}/users` | `rbac.manage` and admin tier | Invite `{email, role_code?}` (role default member, held to the grant ceiling). Calls auth-api `POST /api/v1/s2s/tenants/{tenant}/members` (a new account gets auth-api's temporary password), records the person locally and gives the role. Someone already known in this tenant is not sent to auth-api again, since that route replaces global roles. Optional `roles[]` (global) never admin-like (400). 201 `{user_id, email, tenant_id, created, role_code}`; 502 when auth-api fails. |

Errors: 404 role or person not found; 409 code taken, role in use, default or reserved role, self
lockout, last admin, own status; 422 invalid input, unknown permission code, portal mixed with staff
codes, past end date, unknown status; 403 `admin_required` or `grant_refused`.

Project team members (`/projects/{id}/members`) take `role_code` owner, manager, member or viewer
(default member); anything else is 400 and `client` is refused there (clients come from the portal
invite). Owner and manager hear about a client's milestone decision. What a person may do comes
from their projects role above, not this label.

### Errors and paging

- **403 bodies:**
  - Permission: `{"error", "code": "permission_denied", "required_permission"}`.
  - Subscription: `{"code": "subscription_inactive" | "feature_not_available", "upgrade": true}`.
  - Tenant mismatch: `{"code": "tenant_forbidden"}`.
- **5xx bodies:** always `internal server error`; the detail goes to the log only.
- **Lists:** tasks, tenders, comments and project members take `limit` (default 20, max 500) with `page` or
  `offset`, and answer `{data, total, limit, page, hasMore}`. There is no `page_size`.
- **Gantt:** answers `{data, truncated, limit: 2000, critical_days}`, each task with `critical`.
- **GetTask:** returns the task with `edges.dependencies`, `edges.assignees`, its latest 50
  `comments` (oldest first, each with `author_name`) and `comments_total`.

### Data and events

- **Tender numbers:** come from a per-tenant counter (`document_sequences`, kind `tender`), moved by
  one `INSERT ... ON CONFLICT DO UPDATE ... RETURNING` inside the tender's transaction. They are
  unique per tenant, and a deleted tender never frees its number.
- **Tender committees:** `GET /tenders/{id}/committees` (`tenders.view`) answers `{data: [{id,
  tender_id, tenant_id, name, created_at, edges: {members: [{id, committee_id, tenant_id, user_id,
  role, joined_at, user_name, email}]}}]}`. `user_name` and `email` come from projects_users in one
  lookup for the whole list (empty for someone who never signed in), so a reader without the people
  search still sees who sits on a committee. Adding a member (`tenders.manage`) takes
  `{user_id, role}` as before.
- **Outbox:** events are written in the same transaction as the domain change. Every create,
  update and delete on projects, tasks, milestones, members, comments and tenders also writes an
  `activities` row in that transaction (`services/activity`).
- **`project.milestone.reached`:** fires only when a milestone moves to completed.

## Work management (sprint 12, 2026-11-16)

Plan features gate reads too: `task_tracking` for every task route, the board, My Work, the
calendar and the stream; `gantt_chart` on top of it for the Gantt chart; `team_collaboration` for
comments, mentions and attachments. A missing feature answers 403 `feature_not_available` with
`required_feature` and `upgrade: true`. Every project route goes through membership scoping (404).

### Tasks, assignees and the board

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/tasks` | `tasks.view` or `view_own` | `?status=` one board column (each pages on its own), `?assignee=me\|<user id>` (any assignee), `?due_from=&due_to=` (inclusive, calendar), `?parent_id=<task id>` (a task's subtasks, served by the `(tenant_id, parent_id)` index; anything but a uuid is 400), `?priority`, `limit`, `page` |
| POST | `/projects/{id}/tasks` | `tasks.add` | `assignee_ids: []` (first is primary, members only); `status` must be a project status |
| PUT | `/projects/{id}/tasks/{taskID}` | `tasks.change` or `change_own` | `assignee_ids` replaces the assignees (`[]` clears); `""` dates clear |
| PATCH | `/projects/{id}/tasks/{taskID}/status` | `tasks.change` or `change_own` | `{status}`. Optional `Idempotency-Key` header (at most 128 characters): a key already applied to this task in 24 h changes nothing and answers the task with `Idempotent-Replayed: true` |
| PATCH | `/projects/{id}/tasks/{taskID}/checklist` | `tasks.change` or `change_own` | One operation: `{op: add\|toggle\|rename\|remove\|reorder, item_id, text?, done?, position?}`, applied under the task row lock (`SELECT ... FOR UPDATE`), so two people ticking at once both keep their tick. add takes `text` (at most 500 characters), an optional client `item_id` (letters, digits, `-`, `_`, at most 64; an id already there is a no-op) and `position` (0-based, default last); toggle takes `done` (absent flips); rename takes `text`; remove of a missing item is a no-op; reorder takes `position`. At most 200 items. An item another edit removed answers 404 `checklist_item_not_found`. `Idempotency-Key` works as on the status route. Answers the task |
| PATCH | `/projects/{id}/tasks/{taskID}/dates` | `tasks.change` or `change_own` | `{start_date?, due_date?}`. Breaking a finish-to-start dependency (FS or the old `blocks`; a same-day hand-over is fine) answers 409 `{code: "schedule_conflict", blocking_task_ids}` |
| GET | `/projects/{id}/statuses` | `tasks.view` or `view_own` | `{data: [{key, label, category: todo\|in_progress\|done, order}]}`; default To do, In progress, In review, Done |
| PUT | `/projects/{id}/statuses` | `projects.projects.change` | `{statuses: [...]}`. Keys snake case, `done` required (done category), at most 20; a status tasks still hold cannot be removed. Kept in project metadata `statuses`; the project update drops that key |
| GET | `/projects/{id}/board-counts` | `tasks.view` or `view_own` | `{data: [{status, count}]}`, one GROUP BY: configured columns first, then stray statuses |
| GET | `/projects/{id}/gantt` | `tasks.view` + `gantt_chart` | `{data: [task + critical], truncated, limit: 2000, critical_days}`. Critical path over finish-to-start links, durations from start and due dates |
| GET | `/my-work` | `tasks.view` or `view_own` | Open tasks assigned to me across the projects I can see. `?bucket=overdue\|today\|week\|later`, `?tz=` (IANA, default UTC), `?due_from&due_to`, `limit`, `page`. Soonest due first; `edges.project {id, name}` |
| GET | `/my-work/counts` | `tasks.view` or `view_own` | `{data: {overdue, today, week, later}}` in one query |

- **Assignees** live only in `task_assignees`; a task returns them as `edges.assignees`
  (`{user_id, is_primary}`, primary first). There is no `assignee_id` any more.
- **Buckets:** overdue before today, today, week the next six days, later after that or undated.
  `done` tasks are left out.
- **Completion:** moving to `done` sets progress 100 and `completed_at`; leaving `done` clears
  `completed_at`.
- **Server-owned metadata:** `tasks.metadata.status_mutations` and `checklist_mutations`
  (idempotency keys), `tasks.metadata.checklist` (`[{id, text, done}]`, changed only through the
  checklist route), `tasks.metadata.timers` (running timers, see Time),
  `comments.metadata.mentions` and `comments.metadata.idempotency_key` are never taken from a
  client. A task PUT locks the task row too, so its metadata write never undoes a tick, a key or a
  timer written meanwhile.

### Members and names

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/members` | `members.view` | `{data, total, limit, page, hasMore}`, longest standing first, each member with `name` and `email` from `projects_users` (the copy of the SSO identity made on first sign-in; both empty until then). `?q=` searches name or email (case-insensitive substring, wildcards literal), `limit` (default 20, max 500), `page` |

- Names come from one batched `projects_users` read per page (the `(tenant_id,
  auth_service_user_id)` unique index), never one query per row. The search is an `EXISTS` probe
  of that index per member of the project, whose rows come from the `(tenant_id, project_id,
  user_id)` index, so it never scans the tenant's users.
- The same batched read names comment authors (`author_name` on every comment: lists, the task
  detail's latest 50, create and edit answers) and activity actors (`actor_name` on the project
  and task feeds). Empty means the person has not signed in to projects (or a service call); the
  UI shows a fallback. Nobody needs `rbac.manage` to see a teammate's name any more.

### Comments, mentions and attachments

| Method | Path | Permission | Notes |
|---|---|---|---|
| POST/PUT | comment routes as before | as before | Body is rich text, sanitised to the editor's tags. A Tiptap mention `<span data-type="mention" data-id="<auth user id>">` of a project member notifies them; the author and non-members never. An edit notifies only people it newly mentions. Answers carry `author_name` |
| POST | `/projects/{id}/comments`, `/projects/{id}/tasks/{taskID}/comments` | `comments.add` | Optional `Idempotency-Key` (at most 128 characters), unique per tenant and author: a repeat within 24 h answers 200 with the comment the first request made and `Idempotent-Replayed: true` (no second row, notice, activity entry or live hint). The key is kept in `comments.metadata.idempotency_key`, found through the `(tenant_id, user_id, created_at)` index, and a transaction advisory lock on (tenant, author, key) makes racing replays apply once. The same key on another task or the project answers 409 `idempotency_key_reused` |
| POST | `/projects/{id}/attachments/uploads` | `comments.add` | `{file_name, content_type, size, task_id?}` gives `{key, upload: {url, method: PUT, headers, expires_at}, max_bytes, allowed_types}`. PUT the file to `upload.url` with exactly `upload.headers` |
| POST | `/projects/{id}/attachments` | `comments.add` | `{key, file_name, task_id?}` after the PUT. The stored bytes are checked (size, sniffed type); a bad file is deleted, 400. Confirming twice returns the same row |
| GET | `/projects/{id}/attachments` | `comments.view` | Newest first, `?task_id`, paged; each with a signed `url` (15 minutes) |
| GET | `/projects/{id}/tasks/{taskID}/attachments` | `comments.view` | The task's files |
| DELETE | `/projects/{id}/attachments/{attachmentID}` | `comments.manage` or `delete_own` (uploader) | Removes the row, then the stored file |

- Keys: `projects/{tenant}/attachments/{project}/{task id or "project"}/{uuid}.{ext}`, private bucket.
- Limits: `ATTACHMENTS_MAX_BYTES` (default 25 MB), `ATTACHMENTS_ALLOWED_TYPES` (PDF, text and
  CSV, JPEG, PNG, WebP, Word, Excel), `ATTACHMENTS_UPLOAD_TTL` (15m). Storage is the shared
  `OBJECT_STORAGE_*`; without it the upload routes answer 503 `uploads_unavailable`.

### Live updates

`GET /projects/{id}/stream` (`tasks.view` + `task_tracking`) is SSE. Read it with fetch and an
`Authorization` header, plus `Accept: text/event-stream` (which skips the 30 s request timeout and
the rate limiter). It sends `event: connected`, then `task.created`, `task.updated`,
`task.deleted`, `task.moved`, `comment.created` and `attachment.added` with data
`{type, project_id, task_id?, id?, status?, actor_id?}`, and a heartbeat comment every 15 s. Events
are hints sent after the commit through the shared Broadcaster (`_rt.projects.work.*`, every pod);
refetch through the routes above, and refetch everything after a reconnect.

### Events (outbox, `project.>`)

One event per recipient, never to the actor. Payload: `project_id, project_name, task_id,
task_title, actor_id, actor_name, recipient_user_id, recipient_email, recipient_name,
comment_excerpt, action_path` (`/{org}/projects/{id}/tasks?task={id}`). Recipient email and name
come from `projects_users` and may be empty for someone who never signed in to projects.

- **`project.task.assigned`:** people newly added to a task (create or update).
- **`project.task.mentioned`:** each member mentioned in a comment; plus `comment_id` and the
  comment as plain text (200 characters). `task_id` is empty for a project comment.
- **`project.task.status_changed`:** to the task's assignees; plus `from_status`, `to_status`,
  `to_status_label`.

## Time (sprint 13, 2026-11-16)

ERP owns timesheets. These routes read and write the signed-in user's ERP timesheet over S2S
(`internal/platform/erp/timesheets.go`, erp-api `/hrm/attendance/timesheets/for-user`); projects-api
stores no hours. Every route needs the `time_tracking` feature and ERP's `attendance` feature (the
hours land on ERP timesheets, and erp-api lets the service key past its own plan gate, so the
user's token is checked here). Either missing answers 403 `feature_not_available` naming it. Every
route needs a signed-in user (401 for a service key). `?tz=` is an IANA zone, default
Africa/Nairobi; it decides where a day starts.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/time/week` | `time.view_own` | `?week_start=` any date of the week (default this week), `?tz=`. `?user_id=` reads someone else's week and needs `time.view`. Answers the week below |
| PUT | `/time/entries` | `time.add` | `{project_id, task_id?, date, hours, note?, billable?}` sets the day's hours (0 to 24, two places) for that project and task, opening the Monday to Sunday timesheet on ERP when none covers the date. `user_id` in the body logs for someone else and needs `time.manage`. Answers ERP's `{employee_id, timesheet, entry}` |
| POST | `/time/week/submit` | `time.add` | `{week_start?}` sends ERP's submit for the user's timesheets over that week. `{data: [timesheet]}`. Approval and rejection stay in ERP |
| GET | `/time/timer` | `time.view_own` | The user's running timer anywhere: `{data: {project_id, task_id, task_title, started_at} \| null}` |
| POST | `/time/timer/stop` | `time.add` | `{project_id, task_id?, started_at, stopped_at, note?, billable?}` (RFC 3339 from the browser, so an offline stop logs the real run; at most 24 h; not in the future). Adds the time to the entries, split at midnight in `?tz=` (one ERP add per date, each in its own week), then clears the user's timer on the task. `{segments: [{date, hours}], entries: [...]}`. Send `Idempotency-Key` (projects-ui uses `stop:{task or project}:{started_at}`): see Timer stops below |
| GET | `/time/people` | `time.view` | The tenant's staff who have signed in to projects, never portal clients, for the week page's person picker. `?q=` matches name or email (any case); paged with `limit` and `page`. `{data: [{user_id, name, email}], total, ...}` |
| GET | `/tasks/{taskID}/timer` | `time.view_own` | The user's timer on the task, `{data: timer \| null}` |
| POST | `/tasks/{taskID}/timer` | `time.add` | Starts the user's timer on the task. One timer per user: one running on another task is stopped first (logged as above, `?tz=`), listed in `stopped`. Starting the running timer again keeps its start. `{timer, stopped: [...]}` |
| DELETE | `/tasks/{taskID}/timer` | `time.add` | Discards the user's timer on the task without logging. 204 |

`time.view` and `time.manage` imply `view_own` and `add`. Project and task routes go through
membership scoping (404).

- **Week:** `{week_start, week_end, days[7], status, editable, timesheets: [{id, period_start,
  period_end, status, rejection_reason?, editable}], rows: [{project_id, project_name, task_id?,
  task_title?, billable, hours: {date: h}, notes?: {date: text}, total}], day_totals: {date: h},
  total, billable_total}`. `status` is `none` (nothing logged yet), `draft`, `submitted`,
  `approved`, `rejected`, or `mixed` when ERP has several timesheets over the week. A row with
  `project_id: null` is time logged in ERP without a project. Hours are regular plus overtime.
- **Billable:** defaults from the project's `billing_type` (only `time_and_materials` bills hours);
  `billable: true` on any other project is 422 `validation_error`. The project's rate is
  `metadata.hourly_rate` (decimal string, above zero, two places at most, validated on project
  create and update) in the project's `currency`.
- **Timer state:** `tasks.metadata.timers` is `{auth user id: RFC 3339 start}`, written in one jsonb
  statement and server owned like `status_mutations` (a task update never takes it from a client).
  The browser keeps its own copy for an offline stop.
- **Errors:** 409 `no_employee_record` when the user has no ERP employee record (with a message to
  ask HR); ERP's 409 `timesheet_locked` (the week is submitted or approved) and
  `nothing_to_submit` pass through; 422 `validation_error`; 503 `erp_unavailable` without ERP;
  502 `erp_unavailable` when ERP does not answer. A timer stop across midnight that fails after
  its first date adds `logged_segments` to the error so a retry sends only the rest.
- **Timer stops:** a stop adds hours (it is not a set), so with an `Idempotency-Key` it logs once
  across every pod (`internal/services/timetracking/stopguard.go`, shared Redis). A key already
  done within 24 h answers 200 with `replayed: true`, header `Idempotent-Replayed: true`, and logs
  nothing. While the first request with the key is still logging, a duplicate gets 409
  `stop_in_progress` (retry shortly; it is never told "done" early). The done marker is written only
  after every date logged, and a failed or partial stop leaves none, so a retry with the same key
  goes through. With Redis unreachable a keyed stop is refused with 503 `stop_guard_unavailable`
  rather than risk the same hours twice. Starting a timer that stops another one uses a fixed key
  per run (`auto-stop:{task}:{start}`).
- **Figures:** EVM and utilisation read the same ERP hours (`project-hours`: approved and
  submitted regular plus overtime), so a logged and submitted hour shows there with no change.

## QA and acceptance

One place where a tenant or Codevertex staff run acceptance for a service, a project or other work.
A template holds the criteria and the pass rule; a session freezes them, invites the people who
test or sign, records their verdicts, opens tickets for severe failures and produces the signed
report.

### Permissions

The codes come from this service's local RBAC (see Access above), not from the auth-api token.
projects_admin, superuser and the platform owner hold all of them.

| Code | Grants |
|---|---|
| `projects.qa.view` | Read templates, sessions, invites, results, defects, the outcome and the report |
| `projects.qa.run` | Record results as a signed-in team member (includes view) |
| `projects.qa.manage` | Templates, criteria, sessions, invites, open, close, decide and raise defects (includes everything) |

Platform templates (no tenant) are created and changed only by the platform owner; every tenant
reads the active ones.

### Tenant routes (`/api/v1/{tenantID}/qa`, JWT)

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/catalog/features?service=` | view | Catalogue features for the subject picker; `available:false` until the catalogue read is switched on |
| GET | `/templates?service_tag=&status=&page=&limit=` | view | Own templates and active platform templates |
| POST | `/templates` | manage | `{name, kind, service_tag, status, pass_rule, metadata, platform}` |
| GET | `/templates/{templateID}` | view | With criteria in order |
| PATCH | `/templates/{templateID}` | manage | `{name, service_tag, status, pass_rule, metadata, clear_review}` |
| POST | `/templates/{templateID}/criteria` | manage | `{criteria: [...]}`, up to 500 per call (the import path) |
| PUT | `/templates/{templateID}/criteria/{criterionID}` | manage | Replaces one criterion |
| DELETE | `/templates/{templateID}/criteria/{criterionID}` | manage | Sessions keep their snapshot |
| GET | `/sessions?status=&page=&limit=` | view | |
| POST | `/sessions` | manage | `{template_id, title, subject_kind, subject_ref, pass_rule, tenant_name}` |
| GET | `/sessions/{sessionID}` | view | |
| GET | `/sessions/{sessionID}/outcome` | view | The pass rule over current results (frozen after close) |
| POST | `/sessions/{sessionID}/open` | manage | draft to open |
| POST | `/sessions/{sessionID}/close` | manage | open to closed; freezes the outcome and stores the report hash |
| POST | `/sessions/{sessionID}/decision` | manage | `{decision: accepted or rejected, reason}`; acceptance needs the pass rule met and keeps the decider's saved signature. Stored in `metadata.decision` with `decided_by` |
| GET | `/sessions/{sessionID}/decision.pdf` | view | The decision as its own page: who decided, when, why, the SHA-256 of the acceptance report it is about, and the signature on an acceptance. 409 until the session is accepted or rejected. The report itself is frozen at close, so it never changes |
| GET | `/sessions/{sessionID}/invites` | view | Masked hints only, never addresses |
| POST | `/sessions/{sessionID}/invites` | manage | `{invites: [{email, name, role}]}`, role tester, signer or observer |
| DELETE | `/sessions/{sessionID}/invites/{inviteID}` | manage | Ends that invitee's access at once |
| GET | `/sessions/{sessionID}/results?history=true` | view | Current verdicts, or all of them |
| POST | `/sessions/{sessionID}/results` | run | `{criterion_id, result, severity, notes, device}` recorded as the caller |
| GET | `/sessions/{sessionID}/defects` | view | Most severe first |
| POST | `/sessions/{sessionID}/defects` | manage | `{criterion_id}`: raise a ticket by hand, or retry a failed one |
| GET | `/sessions/{sessionID}/report.pdf` | view | `X-Document-SHA256` carries the hash |

Field values:

- Criterion `subject_kind`: `feature` (catalogue feature code), `milestone` or `task` (an id in this
  tenant), `none`. `weight`: `must`, `should`, `could`.
- Session `subject_kind`: `service` (a catalogue service tag such as `hadia`), `project` (a project
  id), `general`.
- `result`: `pass`, `fail`, `blocked`, `not_run`. A failure needs `severity` 1 (critical) to 4
  (cosmetic).

### Pass rule

```json
{"require_all_must": true, "blocking_severities": [1, 2], "min_score": 0,
 "weights": {"must": 3, "should": 2, "could": 1}}
```

A session is accepted when every must criterion passed, no failure at a blocking severity is open,
and the weighted score (weight of passed criteria over the weight of all) reaches `min_score`.
Each criterion takes the worst current verdict across its testers. A session may only tighten its
template's rule: keep the must rule, keep every blocking severity, raise the score, never change
the weights.

### Invitee routes (`/api/v1/qa`, no tenant JWT)

| Method | Path | Notes |
|---|---|---|
| GET | `/access/{code}` | What the share link reveals: `{tenant_slug, methods}` |
| POST | `/access/{code}/email` | `{otp_token}` from auth-api `POST /api/v1/auth/public-otp/send` then `/verify` (send `tenant_slug` for branding) |
| POST | `/access/{code}/sso` | Bearer token whose email holds an invite |
| GET | `/invitee/session` | Frozen criteria, my current verdicts, my role; signers and observers also see the outcome |
| PUT | `/invitee/results/{criterionID}` | Testers only: `{result, severity, notes, device}` |
| GET | `/invitee/report.pdf` | Print and sign |
| POST | `/invitee/logout` | Clears the cookie |

The access answer is `{access_token, expires_at, session_id, role}` and also sets an HttpOnly
`qa_access` cookie (path `/api/v1/qa`, SameSite=None and Secure in production). Clients that cannot
keep cookies send the token as `X-QA-Access`. The token is bound to one session and invite and
lasts `QA_ACCESS_TTL` (8 hours); revoking the invite ends it at once. The link alone grants nothing,
and every refusal reads the same, so it never tells whether an address was invited.

### Events (outbox, projects stream `project.>`)

| Subject | When | Payload beyond the common fields |
|---|---|---|
| `project.qa.invite.created` | An address is invited or re-invited | `invite_id, email, name, role, invite_link, invited_by_name` |
| `project.qa.result.failed` | The first severity 1 or 2 failure of a criterion (and a by-hand raise of one) | `criterion_id, criterion_title, area_code, requirement_ref, feature_code, severity, result_id, defect_id, ticket_number, ticket_status, tester_hint, raised_by_hand` |
| `project.qa.session.closed` | Close | `accepted, score, document_hash, signers` |
| `project.qa.session.accepted` / `rejected` | Decision | `reason, document_hash, signers` |

`invited_by_name` is the inviting user's display name read from auth-api (its S2S member list,
`GET /api/v1/s2s/{tenant}/users`, cached for five minutes), or the organisation name when the user
has no name or the lookup fails. It is never taken from the request.

`signers` is `[{email, name}]`: the session's live signer invites, their addresses opened from
`qa_invites.email_enc` at publish time. It is empty when `FIELD_ENCRYPTION_KEY` is not set, and a
signer invited before the key was set is left out. The report and the data frozen at close hold
signer names only, never an address.

Common fields: `session_id, tenant_id, tenant_slug, tenant_name, session_title, status, scope,
subject_kind, subject_ref, owner_id, link`. `scope` is `platform` for a service session (route to
Codevertex ops through the auth-api platform alert channels) and `tenant` otherwise (route to the
session owner and the tenant's team by email and in-app, never to ops).

Consumed: `subscriptions.feature.changed` (`code` or `feature_code` in the payload) flags every
template with a criterion on that feature as `needs_review`.

### Configuration

| Variable | Default | Use |
|---|---|---|
| `QA_HASH_KEY` | derived from `INTERNAL_SERVICE_KEY` | Keys the email hashes and signs access tokens; set it from a secret |
| `FIELD_ENCRYPTION_KEY` | empty | Root key for field encryption (AES-256-GCM): it seals the data keys in `field_keys`, and the values themselves until the first rotation. Without it signers stay hash-only and get no close or decision notice. Never change it by hand once data keys exist: they would no longer open |
| `QA_ACCESS_TTL` | `8h` | Invitee access lifetime |
| `QA_COOKIE_SECURE` | `true` | Secure, SameSite=None cookie; off only on plain HTTP locally |
| `QA_CATALOG_ENABLED` | `false` | Read the feature catalogue from subscriptions-api |
| `QA_UI_BASE_URL` | `https://projects.codevertexafrica.com` | Invite and session links |
| `TICKETING_SERVICE_URL` | in-cluster ticketing-api | Defect tickets |
| `SUBSCRIPTIONS_SERVICE_URL` | in-cluster subscriptions-api | Feature catalogue |

## Client portal (sprint 14, 2026-11-17)

Every route here needs the `client_portal` plan feature (every Projects tier has it); without it
403 `feature_not_available`. Code: `internal/services/portal`, `internal/http/handlers/portal.go`.

### Who is a client

- A client signs in through auth-api's OAuth client `projects-portal` (public PKCE, callback
  `https://projects.codevertexafrica.com/{orgSlug}/portal/auth/callback`, `tenant={orgSlug}` on the
  authorize call). Its `self_signup_role` is `client`, so signing in joins the firm's tenant with
  the global role client (scope projects). JIT maps it to the projects role `client`, which holds
  `projects.portal.view` only; a staff global role beside it wins.
- A client is a `project_members` row with `role_code` client. Its metadata: `portal_status`
  (invited or active), `crm_contact_id`, `contact_name` (snapshot), `email_hash` (keyed with
  `QA_HASH_KEY`), `email_hint` (`j***@example.com`), `invited_by`, `invited_at`, `activated_at`. No
  address is stored; marketflow owns the contact. An invited row has `user_id` 00000000-...; the
  first `GET /portal/projects` of a signed-in client attaches every pending invite whose hash
  matches their SSO email (any case), in the request's tenant only and only when the token belongs
  to that tenant.
- An invite attaches only to a proven address: when one is waiting, projects-api asks auth-api
  (`GET /api/v1/s2s/users/{id}/email-verification`) and attaches it only if the email is verified,
  not a placeholder and the same as the token's. Otherwise nothing is attached, the call still lists
  the client's current projects, and the answer carries `X-Client-Invites: email_not_verified` so
  the portal asks them to verify their email first. A self-registered account typing a client's
  address therefore cannot claim the invite. auth-api is asked only when an invite is waiting.
- Client rows are never team membership: staff scoping, the team list and its routes, mentions and
  assignees all leave them out. `POST /members` and `PUT /members/{userID}` refuse `role_code`
  client.

### Team routes (membership scoping, 404 outside it)

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/clients` | `portal.manage` | `{data: [{id, project_id, user_id, crm_contact_id, name, email_hint, status, invited_at, activated_at}]}` |
| POST | `/projects/{id}/clients` | `portal.manage` | `{crm_contact_id}`. Reads the contact from marketflow; 201 `{client, resent: false}`, or 200 `{client, resent: true}` when the contact is still at the invite stage (the invite goes again). 404 `contact_not_found` (unknown or erased), 422 `validation_error` (no or bad email in the CRM), 409 `already_client`, 503 `crm_unavailable` |
| DELETE | `/projects/{id}/clients/{memberID}` | `portal.manage` | Revokes an invite or an active client at once. 204 |
| PATCH | `/projects/{id}/tasks/{taskID}/sharing` | `portal.manage` | `{client_visible: bool}`. `{id, client_visible}`. `tasks.metadata.client_visible` is server owned: a task update never sets it |
| PATCH | `/projects/{id}/attachments/{attachmentID}/sharing` | `portal.manage` | `{client_visible: bool}`. Answers the attachment with its link |
| GET | `/projects/{id}/client-thread` | `comments.view` | The client thread, paged, oldest first, each entry with `author_kind` and `author_name` (see Client thread) |
| POST | `/projects/{id}/client-thread` | `comments.add` | `{content}` (rich text, sanitised), optional `Idempotency-Key` |

project_manager now holds `portal.manage` (it held `portal.view`), so a project manager invites
their own clients. Marking a milestone ready for review is the existing milestone update with
`status: "ready_for_review"`. The team's `GET /projects/{id}/milestones` and
`GET /projects/{id}/milestones/{milestoneID}` answer each milestone with `last_decision` (see
Milestone review), so the team reads the client's change request in place.

### Client routes (`projects.portal.view`)

Every route with a project answers 404 unless the caller is an active client of that project,
whatever else they hold. Nothing here returns budgets, costs, hours, estimates, EVM, margins,
assignees, metadata or internal comments: the answers are built field by field.

| Method | Path | Answer |
|---|---|---|
| GET | `/portal/projects` | Paged `[{id, name, status, start_date, end_date, progress: {tasks_total, tasks_done, percent, milestones_total, milestones_done, awaiting_review}}]`; attaches pending invites first. The progress counts the same way as the project page (all tasks, milestones completed or approved, `awaiting_review` the ones up for the client's decision), computed for the whole page in two grouped queries |
| GET | `/portal/projects/{id}` | `{id, name, status, start_date, end_date, progress, total_tasks, completed_tasks, total_milestones, completed_milestones, awaiting_review, next_milestone: {id, name, status, target_date} \| null}`. Progress is done tasks over all tasks |
| GET | `/portal/projects/{id}/milestones` | `{data: [{id, name, description, status, target_date, completed_at, can_decide, last_decision: {decision: approved \| changes_requested, comment, decided_at, decided_by_name} \| null}]}` |
| POST | `/portal/projects/{id}/milestones/{milestoneID}/decision` | `{decision: approve \| request_changes, comment}` (comment required for request_changes, at most 2000 characters). `{id, status, decision}`. 409 `milestone_not_ready` unless the milestone is `ready_for_review` |
| GET | `/portal/projects/{id}/tasks` | Paged shared tasks `[{id, title, description, status, status_label, start_date, due_date, progress, completed_at}]` |
| GET | `/portal/projects/{id}/files` | Paged shared files `[{id, file_name, file_size, mime_type, uploaded_at, task_id, url}]`, signed links for 15 minutes |
| GET | `/portal/projects/{id}/invoices` | Paged `{data: [Invoice], total, page, limit, hasMore, available: true}` from treasury: sent and paid invoices only (never drafts, voids or cancellations), newest first (see Billing for the Invoice shape). When treasury is not reachable: `{data: [], available: false, note}` |
| GET | `/portal/projects/{id}/thread` | The client thread, paged: `[{id, content, author_id, author_name, author_kind: client \| team, created_at, updated_at}]` |
| POST | `/portal/projects/{id}/thread` | `{content}`, optional `Idempotency-Key` (a key used on an internal comment answers 409 `idempotency_key_reused`) |

### Milestone review

Milestone statuses gain `ready_for_review`, `approved` and `changes_requested`. The team sets
`ready_for_review`; only a client's decision sets `approved` or `changes_requested` (the team's
update answers 400). The decision's who, when and comment are kept in the milestone's activity
entry (`changes.client_decision`, `comment`, `decided_by`, `decided_at`); the milestone metadata
column added in sprint 15 holds billing only. Two clients deciding at once apply one decision (row
lock).

`last_decision` on the team's and the portal's milestone lists is read back from those entries:
`{decision, comment, decided_by_name, decided_at}`, where `decision` is the outcome (`approved` or
`changes_requested`), the newest decision per milestone, `null` when no client decided. One query
serves the whole list (`DISTINCT ON` the milestone over the project's rows of the
`(tenant_id, project_id, occurred_at)` activities index) plus one batched name lookup.

### Client thread

Comments with `task_id` empty and server-owned `metadata.thread = "client"`. The project comment
list leaves them out; the portal shows nothing else. A comment's `thread` key never comes from a
client. Mentions on the thread notify nobody.

Each entry, on the list and on the POST answer of both routes, carries `author_name` and
`author_kind`: `client` for a post made on the portal route, `team` for one made on the team
route. The kind is stored on the comment when it is posted (server-owned `metadata.author_kind`),
so revoking a client later never turns what they said into the team's words, and reading the
thread needs no lookup.

A post tells the other side, in the post's transaction, one event per person and never the
poster: a client's post goes to the project's owner and its owner and manager members
(`project.client_thread.posted`), a teammate's to each signed-in client
(`project.client_thread.replied`). A client still at the invite stage gets no reply notice; the
invite is their way in, and the reply is waiting in the thread once they sign in.

### Events (outbox, `project.>`)

"The task notice fields" are `project_id, project_name, task_id (""), task_title (""), actor_id,
actor_name, recipient_user_id, recipient_email, recipient_name, comment_excerpt, action_path`,
the recipient read from `projects_users`.

| Subject | To | Payload |
|---|---|---|
| `project.client.invited` | the contact | `project_id, project_name, member_id, tenant_slug, portal_path (/{org}/portal), action_path (/{org}/portal/projects/{id}), actor_id, actor_name, recipient_name, recipient_email, recipient_phone, resent` |
| `project.milestone.ready_for_review` | each signed-in client, one event each, in the milestone's transaction; then each client still at the invite stage, after commit | the task notice fields plus `milestone_id, milestone_name, target_date`; `action_path` `/{org}/portal/projects/{id}?milestone={mid}`. For an invited client `recipient_user_id` is "", `recipient_email`, `recipient_phone` and `recipient_name` are the CRM contact's as marketflow holds them at send time, and `member_id` is the client row |
| `project.milestone.approved`, `project.milestone.changes_requested` | the project owner and owner or manager members, one each, never the client | plus `milestone_id, milestone_name, decision, comment_excerpt, decided_at`; `action_path` `/{org}/projects/{id}/milestones?milestone={mid}` |
| `project.client_thread.posted` | the project owner and owner or manager members, one each, never the poster and never a client | the task notice fields plus `comment_id, author_kind (client)`; `comment_excerpt` is the post as plain text, at most 200 characters; `action_path` `/{org}/projects/{id}/client-thread` |
| `project.client_thread.replied` | each signed-in client, one each, never the poster | as posted, `author_kind` team; `action_path` `/{org}/portal/projects/{id}?tab=messages` (the portal project's Messages tab) |

The invited client's review notice is the one notice that needs a network read: projects keeps no
copy of a client's address (only its keyed hash), so the address comes from marketflow. I write
it after the milestone commits, outside the transaction, with a 5 second timeout per contact, so
a marketflow outage never fails or holds up the team's update. A contact marketflow cannot read,
an erased one, or one with neither an email nor a phone is skipped with a warning in the log. A
crash between the commit and that write loses the invited clients' notices only; the signed-in
clients' notices were written with the milestone.

## Billing and profitability (sprint 15, 2026-11-17)

Treasury owns invoices, payments and eTIMS; ERP owns the hours. projects-api creates customer
invoices in treasury over S2S and keeps only a milestone's invoice id, number and reference.
Every create sends `keep_draft: true`, so the invoice comes back a `draft` (owner, 2026-11-17):
treasury would otherwise approve a service's invoice on create (system origin). The firm approves
and sends it in treasury, and sending is when it goes to eTIMS and its revenue posts to
the project (`metadata.project_id` on the revenue journal lines). Code:
`internal/services/billing`, `internal/http/handlers/billing.go`,
`internal/platform/treasury/invoices.go`, `internal/platform/erp/billing.go`.

### Terms

Project metadata, validated on the project update: `billing_type` (`fixed`, `time_and_materials`,
`retainer`, `non_billable`), `contract_value` (number), `hourly_rate`, `retainer_amount` (decimal
strings, above zero, two places), `retainer_hours` (number, zero or more), `retainer_rollover`
(boolean), `tax_code` (`VAT-16`, `VAT-8`, `VAT-0` or `VAT-EXEMPT`, treasury's tax catalogue
codes, sent with its rate on every line; unset sends no VAT, because treasury fills no tax on a line
without an item), `crm_contact_id` (the client in marketflow, who the invoice is for; its name goes
as `customer_name` because treasury keeps the CRM id only when the CRM confirms it) and
`cost_center_id`. Nothing is invoiced for a non-billable project or one without a client (422).

Milestone metadata (new column, read only, never filtered): `amount` (decimal string) or
`amount_pct` (share of the contract value, 0 to 100), and once invoiced `invoice_id`,
`invoice_number` and `invoice_ref`. A milestone with an invoice cannot be deleted (422); void the
invoice in treasury, clear the price, then delete.

### Routes (`milestone_billing` feature, membership scoping)

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/billing` | `billing.view` | `{terms, milestones: [{id, name, status, amount, amount_pct, bill_amount, invoice_id, invoice_number, invoice}], invoices, invoices_total, unbilled_hours, unbilled_estimate, treasury_unavailable, erp_unavailable}`. One milestone query, one treasury by-references batch, one treasury by-project page (drafts included) and one ERP hours read. Treasury or ERP down sets the flag and leaves that part empty |
| PUT | `/projects/{id}/billing/milestones/{mid}` | `billing.manage` | `{amount}` or `{amount_pct}`, both null clears. 422 while the milestone has a live invoice; once it is voided, cancelled or deleted the price can change and the link is dropped |
| POST | `/projects/{id}/billing/milestones/{mid}/invoice` | `billing.manage` | Draft invoice for the client, one line "{project}: {milestone}" at `bill_amount`. Returns the existing invoice on a repeat |
| POST | `/projects/{id}/billing/time-invoice` | `billing.manage` | `{from, to}` (dates, at most a year). `time_and_materials` with an `hourly_rate` only. Approved, billable, unbilled ERP hours dated in the period, one line per person (hours at the rate, sorted by name). `{invoice, entries, hours, warning}`. 422 `nothing_to_bill` when the period has none |
| POST | `/projects/{id}/billing/retainer-invoice` | `billing.manage` | `{month: YYYY-MM}`. `retainer` with a `retainer_amount` only. One line "Retainer, {Month YYYY} ({n} hours included)" |
| GET | `/financials/clients` | `financials.view` (`budget_tracking`) | Billable projects rolled up by client and currency: `{clients: [{client_id, client_name, currency, projects, contract_value, invoiced, unbilled, labour_cost, cost_to_date, margin_to_date, margin_pct}], truncated, money_unavailable}`, most profitable first. Reads the portfolio 100 projects a page (one project, task, treasury and ERP batch each), at most 2000 projects |

Write errors carry a `code`: `validation_error`, `nothing_to_bill` (422), `invoice_in_progress`
(409, another click is creating it), `billing_unavailable` (503, treasury, ERP or Redis not
configured), `treasury_refused` and `erp_refused` (422 with the upstream reason), `upstream_unavailable`
(502), `not_found` (404).

`Invoice` (from treasury): `{id, invoice_number, status, payment_status, currency, total_amount,
amount_paid, amount_due, balance_due, invoice_date, due_date, reference_type, reference_id,
is_overdue, public_url}`. `amount_due` and `balance_due` are the same figure (what is still owed, net
of credit notes); treasury's full invoice names it one way and its summary the other, so both are
filled. `public_url` is treasury's view and pay link (`/i/{public_token}`).

Permissions: `projects.billing.view` and `projects.billing.manage` (implies view). project_manager
holds manage; projects_admin holds everything.

### Idempotency and voids

Every invoice carries a treasury reference: `project_milestone` with the milestone id,
`project_time` with a UUIDv5 of the tenant, project and period, `project_retainer` with one of the
tenant, project and month. Treasury's create does not dedupe on the reference, so projects-api reads
it first (`GET /invoices/by-reference`) under a Redis lock per reference (two minutes,
`sharedcache.TryLock`): a retry or a second click returns the first invoice and two clicks cannot
both create one. Without Redis (local runs only) there is no lock. A voided or cancelled invoice would block its reference for good, so the next reference is
derived from the dead invoice's id (a chain, the same on every pod and retry, at most 20 voids per
item).

Time billing runs in three steps keyed by the reference: ERP reserves the period's approved,
billable, unbilled entries (`metadata.billing_ref`) and returns every entry carrying it; treasury
creates the invoice; ERP confirms (`metadata.billed_invoice_id`, overwritten so a deleted draft's
hours move to its replacement). A reserved entry is never reserved again, so no hour is billed twice.
If the create fails the entries stay reserved and a retry bills the same set; if the confirm fails
the answer carries a `warning` and running the period again finishes it. When the period's invoice
is voided, its hours are released (`include_confirmed`) before the next reference reserves them.

### Profitability

`commercial` on project financials and the portfolio gains `labour_cost` (ERP: approved hours at
each person's `salary_details.hourly_rate`), `cost_to_date` (treasury actual cost plus labour) and
`margin_to_date` (invoiced minus cost to date, for every billable type). The fixed price margin at
completion subtracts labour to date from the contract value on top of EAC; time and materials and
retainer margins are to date. Payroll is not booked against projects in treasury, so labour is never
counted twice. `hours` gains `unbilled_billable`.

## Planning depth (sprint 16, 2026-11-17)

Workload, baselines and slips, a risk register, change requests, project templates, recurring
tasks, status rules and automations. Code: `internal/services/planning` (workload, baselines,
risks, change requests, templates), `internal/services/tasks` (`rules.go`, `automations.go`,
`recurrence.go`, `planning.go`), `internal/http/handlers/planning.go`. Every route under
`/projects/{id}` goes through membership scoping (404 outside it). Every write records an activity
entry and an outbox event (`project.>` stream) in its own transaction.

### Gating and permissions

| Area | Plan feature | Permissions |
|---|---|---|
| Workload | `workload_planning` | `workload.view`, `workload.manage` (capacity settings) |
| Baselines, slips, Gantt baseline | `task_tracking` + `gantt_chart` | `baselines.view`, `baselines.add`, `baselines.delete` |
| Status rules, task moves, automations | `task_tracking` + `project_automation` | read rules and moves: `tasks.view` or `tasks.view_own`; `automation.view`; `automation.manage` (rules and automations) |
| Risks | module only | `risks.view`, `risks.add`, `risks.change`, `risks.delete` |
| Change requests | module only | `change_requests.view`, `change_requests.add`, `change_requests.manage`; deciding: `change_approvals.manage` |
| Templates | module only | `templates.view`, `templates.add`, `templates.delete`; starting a project also needs `projects.add` |

All codes are `projects.{module}.{action}`; a module's `manage` implies its other actions. The fleet
action vocabulary has no `approve`, so approving is its own module, `projects.change_approvals.manage`,
which can be granted without the right to edit other people's requests.

Roles: projects_admin holds everything. project_manager: `workload.view`, `baselines.*`, `risks.*`,
`change_requests.manage`, `change_approvals.manage`, `templates.view`, `templates.add`,
`automation.manage`. member: `baselines.view`, `risks.view`, `risks.add`, `change_requests.view`,
`change_requests.add`, `templates.view`, `automation.view`. viewer: `baselines.view`, `risks.view`,
`change_requests.view`. Only projects_admin holds `workload.manage` and `templates.delete`.

Errors carry a `code`: `validation_error` (422), `not_found` (404), `status_rule_blocked` (422),
`schedule_conflict` (409, `blocking_task_ids`), `change_request_not_pending`, `budget_push_in_progress`,
`budget_push_done`, `budget_push_not_needed` (409), `own_change_request`, `not_requester`,
`system_template` (403), plus the usual `permission_denied` and `feature_not_available`.

### Workload (`/workload`)

Demand is each open task's estimate spread evenly over its working days (Monday to Friday) from its
start date to its due date, split equally between its assignees, summed per person and ISO week in
one SQL statement. A task with only a due date is a one-day task; a task that spans only a weekend
spreads over those days; tasks without an estimate or a due date add nothing; done tasks count only
with `include_done=true`. Capacity (2026-11-17): a person ERP holds working hours for (an employee
with a standard work shift) takes ERP's hours per week, net of approved leave and public holidays
(`GET /api/v1/hrm/attendance/capacity`, one batched call per page, each person's answer kept in the
pod for 3 minutes, 4 second timeout), and gets `capacity_source: "erp"`. Everyone else keeps the
tenant's projects settings: `weekly_hours` (40 when unset) and per person overrides, with
`capacity_source: "settings"`. The grid's own `capacity_source` is `erp`, `settings` or `mixed`, and
`erp_unavailable: true` says the ERP read failed and the settings were used. A week over 100 percent
is `overloaded`; zero capacity with any demand is overloaded too. A caller without
`projects.manage` sees demand from the projects they belong to only. Reassigning from the view is the
existing task update (`PUT /projects/{id}/tasks/{taskId}` with `assignee_ids`).

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/workload` | `workload.view` | `?from=YYYY-MM-DD` (default this week; moved to its Monday), `?weeks=1..26` (default 8), `?project_id` (people limited to that project's owner and staff, demand still across every visible project), `?include_done=true`. `{from, to, weeks: ["YYYY-MM-DD"...], default_weekly_hours, capacity_source: "erp"|"settings"|"mixed", erp_unavailable?, people: [{user_id, name, email, weekly_capacity, capacity_source: "erp"|"settings", work_shift?, total_demand, overloaded_weeks, weeks: [{week_start, demand_hours, capacity_hours, load_pct, overloaded, task_count}]}], unassigned: [{week_start, demand_hours, task_count}], truncated}` (at most 500 people) |
| GET | `/workload/tasks` | `workload.view` | `?user_id=` a user id or `unassigned`, `&week=YYYY-MM-DD`, optional `&include_done=true`: the tasks behind one cell, largest share first, at most 100. `{data: [{task_id, title, project_id, project_name, status, due_date, hours}]}` |
| GET | `/workload/settings` | `workload.view` | `{weekly_hours, person_hours: {user_id: hours}, capacity_source}` |
| PUT | `/workload/settings` | `workload.manage` | Same body; hours 0 to 168, at most 2000 overrides. Event `project.workload.settings_updated` |

### Baselines and slips

A baseline is a snapshot (one JSON document in `project_baselines`) of the project's dates, every task
(at most 2000, oldest first, `truncated` beyond) with title, status, start, due, estimate and parent,
and every milestone's target date. At most 50 per project.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/baselines` | `baselines.view` | `{data: [{id, project_id, name, note, task_count, created_by, created_by_name, created_at}]}` newest first |
| POST | `/projects/{id}/baselines` | `baselines.add` | `{name?, note?}` (name defaults to "Baseline {date time}"). 201 with the summary. Event `project.baseline.saved` |
| GET | `/projects/{id}/baselines/{baselineId}` | `baselines.view` | The row with `snapshot: {project_start, project_end, tasks: [{id, title, status, start_date, due_date, estimated_hours, parent_id}], milestones: [{id, name, target_date}], truncated}` |
| DELETE | `/projects/{id}/baselines/{baselineId}` | `baselines.delete` | 204. Event `project.baseline.deleted` |
| GET | `/projects/{id}/slips` | `baselines.view` | `?baseline_id` (default the latest; 404 when there is none). `{baseline, slips: [{kind (task or milestone), id, title, status, baseline_start, current_start, baseline_finish, current_finish, start_slip_days, finish_slip_days, estimate_change_hours}], tasks_compared, slipped, pulled_in, max_slip_days, removed_since, added_since, milestones_slipped}`. Only items whose finish moved (or gained or lost a due date), latest slip first |
| GET | `/projects/{id}/gantt` | unchanged | Gains `baseline` (`?baseline_id`, default the latest): `{id, name, created_at, tasks: {task_id: {id, title, status, start_date, due_date, estimated_hours, parent_id}}, milestones, truncated}`; `null` when there is none or the caller lacks `baselines.view`; 404 for an unknown `baseline_id` |

### Risk register

Likelihood and impact 1 to 5, `score` = likelihood x impact (stored). Status `open`, `monitoring`,
`mitigated`, `occurred`, `closed`. The owner must be on the project's staff team. At most 1000 per
project.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/risks` | `risks.view` | Paged (`?page`, `?limit`), `?status`, `?min_score`, `?owner_id`; highest score first, then soonest due. Rows: `{id, project_id, title, description, category, likelihood, impact, score, owner_id, owner_name, mitigation, status, due_date, created_by, metadata, created_at, updated_at}` |
| POST | `/projects/{id}/risks` | `risks.add` | `{title, likelihood, impact, description?, category?, owner_id?, mitigation?, status?, due_date? (YYYY-MM-DD)}`. 201. Event `project.risk.created` |
| GET | `/projects/{id}/risks/heatmap` | `risks.view` | One grouped query. `{grid: [[n x5] x5] indexed [likelihood-1][impact-1], cells: [{likelihood, impact, count}], total}`; closed and occurred risks are left out unless `?status=all` |
| GET | `/projects/{id}/risks/{riskId}` | `risks.view` | One risk |
| PUT | `/projects/{id}/risks/{riskId}` | `risks.change` | Patch, any field of the create; `owner_id: ""` or `due_date: ""` clears. Rescored on change. Event `project.risk.updated` (with `changes`) |
| DELETE | `/projects/{id}/risks/{riskId}` | `risks.delete` | 204. Event `project.risk.deleted` |

### Change requests

A scope, cost or schedule change raised by a requester and approved or rejected with a comment by
someone holding `change_approvals.manage`, never the requester (403 `own_change_request`). This
sign-off is local to projects; it is not a money decision. Status `pending`, then `approved`,
`rejected` or `withdrawn`.

On approval, in one transaction: the request's `date_shifts` move the listed tasks (each task
locked, activity recorded with `change_request_id`), then every moved task's finish-to-start links
are checked against the new plan as a whole, so moving a chain together is fine and a broken link
refuses the approval with 409 `schedule_conflict` and changes nothing. After commit, a budget change
goes to treasury acting as the approver: with `budget_id` the draft is checked to belong to the
project and updated with `budget` when given; otherwise a project budget is created from `budget`;
then it is submitted, which starts treasury's own budget approval. The budget id is saved before the
submit, so a retry never creates a second budget. Projects never stores a money total of record; the
proposed budget body waits on the request until treasury takes it.

`metadata`: `date_shifts` (`[{task_id, shift_days}]` or `[{task_id, start_date?, due_date?}]`, at
most 200, all in the project), `budget` (a treasury BudgetInput body: `name`, `fiscal_year`,
`period_type`, `start_date`, `end_date`, `currency`, `lines: [{category, name, planned_amount, ...}]`;
`budget_type` and `project_id` are always forced to this project), `budget_id` (an existing treasury
draft), `applied_task_ids` (after approval), `treasury: {status: not_needed|pending|pushing|submitted|failed, budget_id, error, attempts, attempted_at}`.
A `cost` change needs `budget` or `budget_id`; a `schedule` change needs `date_shifts`.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/change-requests` | `change_requests.view` or `change_approvals.manage` | The tenant's requests across the projects the caller may see (`?status=pending` is the approvals queue), paged, newest first |
| GET | `/projects/{id}/change-requests` | same | Paged, `?status` |
| POST | `/projects/{id}/change-requests` | `change_requests.add` | `{title, description?, kind (scope, cost or schedule; default scope), date_shifts?, budget?, budget_id?}`. 201, status pending. Event `project.change_request.submitted` |
| GET | `/projects/{id}/change-requests/{crId}` | view | One request. Rows: `{id, project_id, title, description, kind, status, requested_by, requested_by_name, decided_by, decided_by_name, decided_by_signed, decided_at, decision_comment, metadata, created_at, updated_at}`. `decided_by_signed` is true when the approver's saved signature was kept at approval (`metadata.signature_version`, `metadata.signature_key`) |
| GET | `/projects/{id}/change-requests/{crId}/pdf` | view | The request, its decision and a sign-off block as an A4 PDF (`application/pdf`, `X-Document-SHA256`). An approved request prints the approver's signature above their line: the copy kept at approval, or their current saved signature for an approval made before copies existed. No signature prints a blank line |
| PUT | `/projects/{id}/change-requests/{crId}` | `change_requests.add` (own) or `.manage` | Pending only (409 `change_request_not_pending`). Absent fields stay; `budget: null` removes it, `budget_id: ""` unlinks. 403 `not_requester` for someone else's without manage. Event `project.change_request.updated` |
| POST | `/projects/{id}/change-requests/{crId}/withdraw` | same | Pending only. Event `project.change_request.withdrawn` |
| POST | `/projects/{id}/change-requests/{crId}/approve` | `change_approvals.manage` | `{comment?}`. Keeps the approver's saved signature (see "Approver signatures" in architecture.md), applies the shifts, then pushes the budget; the answer carries `metadata.treasury`. No saved signature still approves. Event `project.change_request.approved` |
| POST | `/projects/{id}/change-requests/{crId}/reject` | `change_approvals.manage` | `{comment}` required. Event `project.change_request.rejected` |
| POST | `/projects/{id}/change-requests/{crId}/push-budget` | `change_approvals.manage` | Retries a `failed` (or stuck `pushing` for two minutes) push. 409 `budget_push_done`, `budget_push_in_progress` or `budget_push_not_needed` otherwise. Event `project.change_request.budget_pushed` on every finished attempt |

### Project templates

A template is a plan without dates: phases (become milestones at `offset_days` from the start),
tasks (`ref`, `title`, `offset_days`, `duration_days` at least 1, `estimated_hours`, `phase_ref`,
`parent_ref`, `depends_on` refs as finish-to-start links, `role`, `wbs_code`, `priority`), roles
(`{code, label, count}`) and the board statuses and status rules. At most 500 tasks, 50 phases, 30
roles, 200 templates per tenant. Three system templates (tenant_id NULL, read-only, seeded and
updated on every start and by projects-migrate): IT rollout, Website build, Consulting engagement.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/project-templates` | `templates.view` | Paged, `?q` on the name; system first, then by name. `{data: [{id, name, description, category, system, task_count, phase_count, duration_days, created_at}]...}` |
| GET | `/project-templates/{templateId}` | `templates.view` | The summary plus `definition: {duration_days, phases, tasks, roles, statuses, status_rules}` |
| DELETE | `/project-templates/{templateId}` | `templates.delete` | 204; 403 `system_template` for a system one. Event `project.template.deleted` |
| POST | `/project-templates/{templateId}/projects` | `projects.add` and `templates.view` | `{start_date (required), name? (defaults to the template's), description?, currency?, metadata?}`. Creates the project owned by the caller (end date = start + duration), milestones, tasks (start + offset, due = start + offset + duration - 1, first board status, `metadata.template_role`), dependencies, statuses and status rules in one transaction. 201 `{project, task_count, milestone_count, roles}`. Events `project.created` and `project.template.applied` |
| POST | `/projects/{id}/save-as-template` | `templates.add` | `{name, description?, category?}`. Offsets from the project start (else its earliest task date); a task's role is its primary assignee's project role; roles count the staff team (owner as project_manager). 201 with the template. Event `project.template.saved` |

### Recurring tasks

A task repeats when its metadata holds `repeat: {freq: daily|weekly|monthly, interval: 1..365,
until?: YYYY-MM-DD}`, set on the normal task create and update (validated, 422 otherwise; `null`
removes it). `recurrence` is server-owned (a client value is dropped): `{series_id, occurrence, key,
previous_task_id, anchor_day, spawned, next_task_id, ended}`.

One job runs every 10 minutes, claimed per period fleet-wide through the shared run-once helper
(`sharedcache.ClaimPeriod`), started from app.Run and stopped with it. It creates the next copy once
the current task is done or its due date has passed, whichever comes first: next due = the next
occurrence after the current due date (or after the completion day when there is none), skipping
rounds already missed so a long-overdue task makes one copy due today or later; the start keeps its
distance from the due date; monthly keeps the series' day of the month (31st becomes 28th or 29th
February, then 31st again). Past `until`, the series ends. The copy takes the title, description,
priority, estimate, parent, WBS code, client metadata, the assignees still on the team (no assigned
notice each round), and the project's first status. The source row is locked and marked spawned in
the same transaction and the occurrence key is checked first, so a retry or a second pod never makes
two. A partial index (`task_recurring_pending`) keeps the scan small. Event `project.task.recurred`.

### Status rules

Stored in project metadata (`status_rules`, written only by its route; a project update drops the
key): `{transitions: [{from, to: [keys]}], requirements: [{to, from?, fields: [...]}]}`. A status
with a transition entry may only move to the listed statuses; a status without one moves anywhere.
Required field codes: `assignee`, `estimated_hours`, `actual_hours` (task `metadata.actual_hours` above
zero), `start_date`, `due_date`, `description`, `comment` (the task has a comment), and
`metadata.<key>` (non-empty). They are checked against the task as it will be after the change, so one
update that fills a field and moves the task passes. Every status change goes through the same
check: the board drag (`PATCH .../status`, idempotent), the drawer (`PUT .../tasks/{taskId}`).
A refused move answers 422 `{error: "Before moving to Done, this task needs actual hours, a comment.",
code: "status_rule_blocked", from, to, reason: transition_not_allowed|missing_fields, missing_fields: [codes]}`.
A task's initial status on create is not a move. Without `project_automation` on the plan the stored
rules and automations stay dormant (kept, not enforced).

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/status-rules` | `tasks.view` or `tasks.view_own` | `{transitions, requirements}` |
| PUT | `/projects/{id}/status-rules` | `automation.manage` | Same body; keys must be the project's statuses, at most 100 of each. Event `project.status_rules.updated` |
| GET | `/projects/{id}/task-moves/{taskId}` | `tasks.view` or `tasks.view_own` (own tasks only) | Why a column is blocked before the drop: `{data: [{status, allowed, reason, missing_fields, message}]}` for every other status |

### Automations

Stored in project metadata (`automations`, written only by its route), at most 25 per project and 5
actions each: `{id, name, enabled, trigger: {to, from?}, actions: [...]}`. Actions: `assign`
(`user_ids`, `mode: add|replace`, default add), `notify` (`user_ids` and/or `recipients: ["assignees"]`,
`message?`, at most 20 people), `set_field` (`field: priority` with low, medium, high or critical, or
`metadata.<key>` for any key that is not server-owned and not `repeat`; `value`). People named must be
on the project's staff team when the rules are saved; anyone who has left by the time a rule runs is
skipped. When a status change matches a rule, its actions run in the same transaction as the change
(after the change itself, so an automation wins over a field set in the same request). Actions never
change the status and write the task directly, so an automation's own change never fires rules again.
Newly assigned people get `project.task.assigned`; the task's activity entry lists the rules that ran
under `changes.automations`.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/automations` | `automation.view` | `{data: [...], limit: 25}` |
| PUT | `/projects/{id}/automations` | `automation.manage` | `{automations: [...]}` replaces the list; new rules get an id. Event `project.automations.updated` |

### Events (outbox, `project.>`)

Every payload carries the ids named; `actor_id` is the signed-in user ("" for the job).

| Subject | Payload |
|---|---|
| `project.workload.settings_updated` | `{weekly_hours, person_overrides, actor_id}` (aggregate: the tenant) |
| `project.baseline.saved` | `{project_id, baseline_id, name, task_count, milestone_count, truncated, actor_id}` |
| `project.baseline.deleted` | `{project_id, baseline_id, actor_id}` |
| `project.risk.created`, `.updated`, `.deleted` | `{project_id, risk_id, title, likelihood, impact, score, status, owner_id, due_date?}`; updated adds `changes` |
| `project.change_request.submitted`, `.updated`, `.withdrawn`, `.approved`, `.rejected` | `{project_id, change_request_id, title, kind, status, requested_by, date_shift_count, has_budget_change, decided_by?, decision_comment?}`; approved adds `shifted_task_ids` |
| `project.change_request.budget_pushed` | the above plus `{treasury_status (submitted or failed), budget_id, error}` |
| `project.change_request.review_requested` | Written with `submitted`, one event per approver candidate: the project owner and its owner and manager members who hold `projects.change_approvals.manage` (one batched RBAC query in the transaction), never the requester. The task notice fields (see Client portal, Events) plus `{change_request_id, title, kind, date_shift_count, has_budget_change}`; `actor_name` is the requester, `comment_excerpt` the description as plain text (at most 200 characters), `action_path` `/{org}/projects/{id}/change-requests?request={crId}` |
| `project.change_request.decided` | Written with `approved` or `rejected`, one event to the requester. As `review_requested` plus `{decision (approved or rejected), decided_at}`; `actor_name` is the decider and `comment_excerpt` the decision comment |
| `project.template.saved` | `{template_id, name, source_project_id, task_count, phase_count, actor_id}` |
| `project.template.deleted` | `{template_id, name, actor_id}` |
| `project.template.applied` | `{project_id, template_id, template_name, task_count, milestone_count, start_date, actor_id}` |
| `project.task.recurred` | `{project_id, task_id, task_title, previous_task_id, series_id, occurrence, due_date, assignee_ids}` |
| `project.status_rules.updated` | `{project_id, rules, actor_id}` |
| `project.automations.updated` | `{project_id, count, actor_id}` |
| `project.task.automation_notice` | `{project_id, project_name, task_id, task_title, rule_id, rule_name, from_status, to_status, to_status_label, message, recipient_ids: [...], action_path}`. One event per rule run with every recipient id. notifications-api fans it out: one email per recipient id it finds in its user table, with an idempotency key per event and recipient |

### Tables

`project_baselines`, `project_risks`, `project_change_requests`, `project_templates` and
`tenant_settings` (migration `20261117065829_sprint_16_planning_depth.sql`), each indexed on its
tenant (and project) columns. Change requests are a table rather than project metadata because they
are listed by status per project and across the tenant (the approvals queue). Templates are a table
because they belong to the tenant, not to a project, and system rows have no tenant. Status rules and
automations live in project metadata: they are read only with their project and never queried across
projects. The workload capacity setting lives in `tenant_settings` because projects had no tenant
level row; it is the fallback for people ERP holds no working hours for.
Deleting a project deletes its baselines, risks and change requests.

## Tenders (sprints 1 and 2, 2026-11-17)

A tender runs from draft to a project: evaluation by a committee, a scored go/no-go decision,
the bid broken into sections that people write and reviewers approve, one or more submissions, the
outcome, and for a won tender the conversion into a project. Everything sits under
`/api/v1/{tenant}/tenders` and is written with its activity entry and its outbox event in one
transaction.

### Gating and permissions

There is no tender feature code in subscriptions-api, so tenders sit under `project_management`:
every mutation needs it (router layer 2) and reads need only the projects module. The permission
codes are `projects.tenders.view|add|change|delete|manage`. The budget retry after a conversion also
needs `budget_tracking` and `projects.financials.manage`, the same gate as the financials budget
proxy. A refused permission is 403 `permission_denied`; a missing feature is 403
`feature_not_available` with `upgrade: true`.

### Statuses

`draft`, `evaluating`, `preparing` (after a go), `no_go`, `submitted`, `under_review`, `shortlisted`,
`awarded`, `lost`, `cancelled`. Only these moves can be made by hand (the status route, or `status`
in an edit): draft and evaluating both ways, preparing back to evaluating, no_go back to evaluating,
submitted to under_review or shortlisted, under_review and shortlisted both ways, any open status to
cancelled, cancelled back to draft. The decision, submit and outcome routes make the other moves. A
refused move is 409 `tender_status_move`. A new tender starts as draft or evaluating. A status
from before this vocabulary (production had no tenders when it changed, so none is expected)
never blocks a tender: it counts as draft in the metrics, projects-ui shows it as Draft, and it can
be moved by hand to draft, evaluating or cancelled. `GET
/tenders/{id}` adds `allowed_moves` (the manual moves from the current status) and
`can_open_project` (membership scoping on the project a converted tender became).

### Routes

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/tenders` | view | Paged. `?q` searches title, client and number; `?sort` is `deadline`, `estimated_value` or `created_at`, `-` for descending (default `-created_at`, missing deadlines and values last); `?status`, `?priority`, `?deadline_before`, `?deadline_after` |
| POST | `/tenders` | add | `{title, client_name, source, status, priority, estimated_value, currency, deadline (YYYY-MM-DD or RFC 3339), description, submission_type, metadata}` |
| PUT | `/tenders/{id}` | change | Partial. `metadata` merges (null removes a key) and never touches the server-owned keys |
| DELETE | `/tenders/{id}` | delete | 409 `tender_converted` while the project it became exists. Stored files go after the commit unless a project still links them |
| POST | `/tenders/{id}/status` | change | `{status, note}`. Event `tender.status_changed` |
| GET | `/tenders/{id}/evaluation-summary` | view | `{count, average_score, min_score, max_score, evaluators: [{evaluator_id, name, score, evaluated_at}], default_criteria, criteria_note, default_threshold}` in one aggregate |
| POST | `/tenders/{id}/decision` | manage | Go/no-go, below |
| GET | `/tenders/{id}/decision/pdf` | view | The current go/no-go decision as a PDF: score, criteria, reason and the decider's signature. 409 `tender_not_decided` before the first decision |
| GET, POST | `/tenders/{id}/sections` | view, manage | Sections, below. The list answers `{data, summary: {total, by_status, ready}}` |
| GET | `/tenders/{id}/sections/pdf` | view | The bid sections as a PDF: each section with its review, then the reviewers' sign-off with the signature each approved with |
| PUT, DELETE | `/tenders/{id}/sections/{sectionID}` | view (the service checks the assignee), manage | |
| POST | `/tenders/{id}/sections/{sectionID}/submit`, `/approve`, `/request-changes` | view (the service checks who) | `request-changes` needs `{comment}`. `approve` keeps the reviewer's saved signature in the section's `metadata` and the row answers `reviewed_by_signed`; `request-changes` clears it |
| GET, POST | `/tenders/{id}/submissions` | view, manage | Submissions, below |
| POST | `/tenders/{id}/outcome` | manage | Outcome, below |
| POST | `/tenders/{id}/convert` | manage and `projects.projects.add` | Conversion, below. A `template_id` also needs `projects.templates.view` |
| POST | `/tenders/{id}/conversion/push-budget` | manage, `projects.financials.manage`, `budget_tracking` | Retries the draft treasury budget: `{budget}` |
| GET | `/tenders/{id}/documents` | view | `{data: [{..., url, stored}]}`, `url` signed for a stored file |
| POST | `/tenders/{id}/documents/uploads` | manage | `{file_name, content_type, size}` gives a presigned PUT (`{key, upload, max_bytes, allowed_types}`) |
| POST | `/tenders/{id}/documents` | manage | `{key, file_name}` confirms an upload (the stored bytes are checked); `{file_url, file_name}` records an https link |
| DELETE | `/tenders/{id}/documents/{docID}` | manage | 409 `document_in_use` when a submission records it |

Committees, evaluations and meetings are unchanged (see "Errors and paging" for the committee shape).
Validation errors are 400 `{error, code: validation_error}`; state refusals are 409 `{error, code}`.

### Go/no-go

`{criteria: [{key, label, weight, score, note}], threshold, decision, comment}`. Each criterion
scores 0 to 5 with a weight above 0; the weighted score is `sum(weight * score) / (sum(weight) * 5) *
100`, one decimal. The recommendation is `go` at or above the threshold (default 65), `review`
within 15 points below it and `no_go` under that. The decision is `go` (status preparing) or `no_go`
(status no_go) and needs a comment whenever it differs from the recommendation. It is stored in
`metadata.go_decision` with the decider, the time and the committee's evaluation count and average;
an earlier decision moves to `metadata.go_decision_history` (the last 10). A decision can be made
again until the bid is submitted (then 409 `tender_decision_closed`). Event `tender.go_decision`.

### Sections

A section has a title, description, position, assignee, reviewer (never the assignee), due date,
draft document (one of the tender's documents) and status `not_started`, `in_progress`,
`in_review`, `changes_requested` or `approved`. A tender manager edits everything; the assignee may
only move their section between not_started and in_progress and set its draft (403 `not_assignee`
otherwise). The assignee or a manager submits it for review (event
`tender.section.review_requested`). The reviewer or a manager approves it or asks for changes with a
comment (event `tender.section.reviewed`); the assignee never reviews their own section (403
`own_section`), and anyone else gets 403 `not_reviewer`. Sections close with the tender (409
`tender_closed` once it is won, lost, cancelled or no_go).

### Submissions

`{method: online|email|physical, submitted_at, recipient, reference, courier, notes, document_id,
proof_document_id, email_subject, override_sections}`. Email needs the address it went to and
physical the delivery address; the time cannot be in the future. The first submission needs a go
decision (409 `tender_no_go_decision`) and every section approved unless `override_sections` (409
`sections_not_approved`, the override is recorded); it moves the tender to submitted. Later ones
(an amended bid, a clarification) are recorded while the bid is out and leave the status alone.
projects-api does not send the email: the record keeps the details and the reference of the email
the team sent. Event `tender.submitted`.

### Outcome

`{outcome: won|lost, award_date, award_value, contract_reference, contract_start, contract_end,
loss_reason, competitor, competitor_price, lessons}` on a submitted, under review or shortlisted
tender (else 409 `tender_not_submitted`). Won sets awarded (the award value defaults to the
estimated value), lost needs its reason. Stored in `metadata.outcome`. Events `tender.won` and
`tender.lost`. The metrics' win rate is awarded out of awarded plus lost.

### Conversion

`{name, billing_type, contract_value, start_date, end_date, owner_id, template_id, crm_contact_id,
crm_contact_name, skip_team, skip_budget}`, all optional. Only an awarded tender converts (409
`tender_not_won`). In one transaction it creates the project: the tender's title and description,
the currency, `billing_type` (default fixed) and `contract_value` (the award value, else the
estimate), the client as the marketflow CRM contact, the dates (the caller's, else the contract dates
from the outcome, else today; a template sets the end when none is known), the owner (the caller or
a committee member), the team from the committees (chair as manager, observer as viewer, everyone
else as member; the caller joins as manager when someone else owns it), the tender documents linked
as project files (the same stored file, `metadata.linked_from`, never copied and never deleted with
the link), and the template's plan when one is given. `metadata.tender_id` and `tender_number` go on
the project, `metadata.conversion` on the tender. Answer 201 `{project, tender, already_converted,
members_added, documents_linked, template, budget}`.

It is idempotent: converting again returns the same project with 200 `already_converted: true`, or
409 `tender_already_converted` for a caller who cannot see that project. If the project was deleted,
the tender converts again.

When the tender carries a bid budget (`metadata.bid_budget.lines`), a draft project budget is
created in treasury after the commit, as the caller, through the same treasury budget API as the
financials proxy: monthly over the project's dates (a year when there is no end), the bid lines as
they are. It is created, not submitted; the project manager submits it from Financials. The state is
`metadata.conversion.budget.status`: `not_needed`, `skipped`, `not_allowed` (the caller lacks
`projects.financials.manage` or the plan lacks `budget_tracking`), `pending`, `pushing`, `created`
(with `budget_id`) or `failed` (with treasury's reason). A failed push is retried with the
push-budget route; the budget id is kept as soon as treasury answers, so a retry never creates a
second one. Projects never keeps the money itself.

### Metadata

User keys: `crm_contact_id` and `crm_contact_name` (the client in marketflow), `tags` (up to 20
labels), `bid_budget` (`{lines: [{name, category: expense|revenue|capex, planned_amount (decimal
string, two places), notes}]}`, up to 200 lines). Server-owned keys, written only by their routes:
`go_decision`, `go_decision_history`, `outcome`, `conversion`.

### Events (outbox, `project.>`)

The aggregate is the tender. Every payload carries `{tender_id, tenant_id, number, title,
client_name, status, currency, estimated_value, deadline, crm_contact_id}` plus:

| Subject | Extra fields |
|---|---|
| `project.tender.status_changed` | `{previous_status, note}` |
| `project.tender.go_decision` | `{decision, recommendation, weighted_score, threshold, decided_by, previous_status}` |
| `project.tender.section.review_requested` | `{section_id, section, submitted_by, reviewer_id}` |
| `project.tender.section.reviewed` | `{section_id, section, decision (approved or changes_requested), reviewed_by, comment, assignee_id}` |
| `project.tender.submitted` | `{submission_id, method, submitted_at, submitted_by, recipient, reference, resubmission, previous_status, email_subject}` |
| `project.tender.won` | `{award_value, award_date, previous_status}` |
| `project.tender.lost` | `{loss_reason, previous_status}` |
| `project.tender.converted` | `{project_id, project_name, owner_id, converted_by, members_added, documents_linked, budget_status, contract_value, template_id}` |

The conversion also writes `project.created` (and `project.template.applied` with a template).

Person-addressed tender notices (2026-11-17), one event per recipient in the same transaction,
never to the actor. The aggregate is the tender; the payload is the shared notice payload
(`recipient_user_id`, `recipient_email`, `recipient_name`, `actor_id`, `actor_name`,
`action_path`) plus `{tender_id, tender_number, tender_title, client_name}`. notifications-api
sends them by email and WhatsApp.

| Subject | Recipients | Extra fields | Link |
|---|---|---|---|
| `project.tender.notice.go_decision` | committee members and the tender's owner (creator) | `{decision, recommendation, weighted_score}` | `/{org}/tenders/{id}` |
| `project.tender.notice.section_review` | the section's reviewer, else the tender's owner | `{section_id, section}` | `/{org}/tenders/{id}/sections?section={sid}` |
| `project.tender.notice.section_reviewed` | the section's assignee | `{section_id, section, decision, comment_excerpt}` | same |
| `project.tender.notice.won` | committee and owner | `{outcome}` | `/{org}/tenders/{id}` |
| `project.tender.notice.lost` | committee and owner | `{outcome, comment_excerpt (loss reason)}` | `/{org}/tenders/{id}` |
| `project.tender.notice.converted` | committee and owner | `{project_id, project_name}` | `/{org}/projects/{pid}` |

The email submission sent from the system stays open.

### Tables

`tender_sections` and `tender_submissions` (migration `20261117145109_sprint_1_2_tenders.sql`).
Sections are a table because different people edit them at the same time (one JSONB blob on the
tender would lose updates), they are listed in order per tender (index tenant, tender, position)
and each carries its own review trail. Submissions are a table because a tender can be delivered
more than once and each delivery is an append-only record listed per tender (index tenant, tender,
submitted_at). The decision, outcome, conversion, bid budget and CRM client live in tender metadata:
they are read with their tender and never queried across tenders. Neither table has a foreign key
(like the sprint 16 tables); deleting a tender deletes its sections and submissions. Searching
tenders uses case-insensitive `LIKE` on the tenant's rows; a trigram index is the next step if a
tenant's list grows into the thousands.

## Governance and reporting (sprint 7, 2026-11-17)

Status reports with a PDF through the shared reports module (`github.com/Bengo-Hub/reports`),
shared with clients in the portal (sprint 14, US-14.5), a weekly digest, and the governance of
US-7.1 (roles, RACI matrix, decision log).

### Gating and permissions

Every route needs the `project_management` feature, reads included: subscriptions-api has no
separate reports code for Projects (`psProjectsBlock`), and every Projects tier has
`project_management`. The portal's report routes sit behind `client_portal` like the rest of the
portal. New codes, seeded with the registry:

| Code | Granted to | Allows |
|---|---|---|
| `projects.reports.view` | member, viewer (admin has all) | read reports and their PDFs, read the digest switch |
| `projects.reports.manage` | project manager | open, fill, edit, publish and delete drafts; share needs `projects.portal.manage` too |
| `projects.governance.view` | member, viewer | read roles, RACI and the decision log; answer a decision that names you as approver |
| `projects.governance.manage` | project manager | edit roles and RACI, log, edit, supersede and delete decisions |

The financial snapshot of a report is taken and shown only for a caller holding
`projects.financials.view` on a plan with `budget_tracking`; for anyone else `financials` is null
and `financials_hidden` is true when a snapshot exists.

### Status reports

One report per project and period (unique), a draft until published. Opening a draft fills it from
the project:

- `kpis`: `{tasks_total, tasks_done, tasks_overdue, tasks_completed_in_period, percent_complete,
  percent_planned, schedule_index, milestones_total, milestones_done, milestones_overdue,
  open_risks, high_risks, pending_change_requests, pending_scope_changes}`. Progress uses the
  earned value weights without money; `schedule_index` is earned over planned work (null while
  nothing is planned).
- `risks`: the risk register's top 5 open (`open`, `monitoring`) risks by score:
  `{risk_id, title, likelihood, impact, score, status, owner_name, mitigation}`.
- `milestones`: due from the period's start to 30 days past its end, plus any overdue:
  `{milestone_id, name, target_date, status, overdue}`.
- `financials` (financial access only): `{currency, bac, ac, ev, pv, eac, etc, vac, cpi, spi,
  percent_spent, committed, revenue, margin, margin_pct, health, health_reason, treasury_error}`.
  Treasury being down fills `treasury_error` instead of failing the report.
- `suggested`: `{overall, schedule, cost, scope, reasons: {schedule, cost, scope}}`. Schedule from
  the schedule index (0.95 green, 0.85 amber, else red; an overdue milestone makes green amber),
  cost from the earned value health (only with a money snapshot and a budget), scope amber while a
  scope change request waits; overall is the worst. The ratings `rag_overall`, `rag_schedule`,
  `rag_cost`, `rag_scope` start as the suggestion.
- `highlights`: the tasks completed in the period and the milestones reached in it.

A report row: `{id, tenant_id, project_id, title, period_start, period_end, status (draft |
published), rag_overall, rag_schedule, rag_cost, rag_scope, narrative (sanitised rich text),
highlights[], risks[], milestones[], kpis, financials, suggested, filled_at, client_visible,
include_financials, shared_at, shared_by, published_at, published_by, created_by, updated_by,
created_at, updated_at, project_name, created_by_name, published_by_name, shared_by_name,
financials_hidden}`. RAG values are `green`, `amber`, `red` or `""` (not rated).

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/status-reports` | `reports.view` | Paged, `?status=draft\|published`, newest period first (the project's history) |
| POST | `/projects/{id}/status-reports` | `reports.manage` | `{period_start?, period_end? (YYYY-MM-DD), title?}`; without dates the last full week (Monday to Sunday). At most 100 days. 201 with the filled draft; 409 `report_exists` for a period already reported |
| GET | `/projects/{id}/status-reports/{rid}` | `reports.view` | One report |
| PUT | `/projects/{id}/status-reports/{rid}` | `reports.manage` | Draft only (409 `report_published`). Any of `{title, rag_overall, rag_schedule, rag_cost, rag_scope, narrative, highlights[] (at most 20, 300 characters each), risks[] (at most 20), milestones[] (at most 30)}` |
| POST | `/projects/{id}/status-reports/{rid}/refresh` | `reports.manage` | Draft only. Fills risks, milestones, KPIs, the suggestion and (financial access) the money snapshot again; keeps the ratings, narrative and highlights |
| POST | `/projects/{id}/status-reports/{rid}/publish` | `reports.manage` | Needs `rag_overall` (422). Event `project.status_report.published` |
| DELETE | `/projects/{id}/status-reports/{rid}` | `reports.manage` | Draft only. 204 |
| POST | `/projects/{id}/status-reports/{rid}/share` | `reports.manage` and `portal.manage` | Published only (409 `report_not_published`). `{include_financials}`; including them needs financial access (403). The first share sends `project.status_report.shared` to each client; a later call only changes `include_financials` |
| POST | `/projects/{id}/status-reports/{rid}/unshare` | `reports.manage` and `portal.manage` | Takes it out of the portal. Event `project.status_report.unshared` |
| GET | `/projects/{id}/status-reports/{rid}/pdf` | `reports.view` | Inline PDF with `X-Document-SHA256`; a draft says so in its subtitle; financials only with financial access |

### Shared reports in the portal (`projects.portal.view`, `client_portal`)

Each route answers 404 unless the caller is an active client of the project (the same `clientScope`
as the rest of the portal) and the report is published and shared.

| Method | Path | Notes |
|---|---|---|
| GET | `/portal/projects/{id}/status-reports` | Paged, newest period first |
| GET | `/portal/projects/{id}/status-reports/{rid}` | `{id, project_id, project_name, title, period_start, period_end, rag_overall, rag_schedule, rag_cost, rag_scope, narrative, highlights, risks, milestones, kpis, financials?, published_at, shared_at}`. No author or suggestion; risks carry no `risk_id`; `financials` and `rag_cost` only when the project manager included financials |
| GET | `/portal/projects/{id}/status-reports/{rid}/pdf` | The same content as a PDF |

The share notice links to `/{org}/portal/projects/{id}?tab=reports&report={rid}`.

### Weekly digest

Every Monday from 05:00 UTC (08:00 in Nairobi) one job, claimed across pods through the shared
run-once helper (`ClaimPeriod`, like the recurring task job), writes one `project.digest.weekly`
per staff member who has something in it, across their open projects:

- `overdue`: their tasks past due; `due_this_week`: their tasks due from today to Sunday;
- `milestones`: milestones due this week or overdue, for projects they lead (owner, owner or
  manager member);
- `rising_risks`: open risks whose score rose in the past 7 days or new risks scored 15 or more,
  for their own risks and the projects they lead;
- `pending_approvals`: pending change requests of projects they lead when they hold change
  approvals (never their own), and logged decisions naming them as an approver they have not
  answered.

Payload: `{recipient_user_id, recipient_email, recipient_name, week (2026-W47), week_start,
week_end, overdue_count, due_count, milestone_count, risk_count, approval_count, overdue[],
due_this_week[], milestones[], rising_risks[], pending_approvals[], action_path ""}`; each list
holds at most 5 `{title, project, due?}` and the counts are complete. Idempotent per person and ISO
week: a `project_digest_sends` row (unique tenant, user, week) is written in the event's
transaction. Clients, people who left a project and deactivated people get none.

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/settings/digest` | `reports.view` | `{weekly_enabled}`; on unless switched off |
| PUT | `/settings/digest` | `reports.manage` and the admin tier | `{weekly_enabled}` (stored in `tenant_settings`, key `digest`) |

### Governance roles, RACI and the decision log (US-7.1)

| Method | Path | Permission | Notes |
|---|---|---|---|
| GET | `/projects/{id}/governance/roles` | `governance.view` | `{data: [{id, role, title, user_id, user_name, person_name, organisation, responsibilities, created_at, ...}]}`. `role` is `sponsor`, `steering_committee`, `project_board`, `project_manager`, `quality_assurance`, `stakeholder` or `other` |
| POST | `/projects/{id}/governance/roles` | `governance.manage` | `{role, title?, user_id? (a teammate), person_name? (someone outside), organisation?, responsibilities? (rich text)}`; a teammate or a name is required. At most 200 |
| PUT | `/projects/{id}/governance/roles/{roleId}` | `governance.manage` | Patch; `user_id: ""` clears |
| DELETE | `/projects/{id}/governance/roles/{roleId}` | `governance.manage` | 204 |
| GET | `/projects/{id}/raci` | `governance.view` | `{data: [{id, activity, task_id, task_title, accountable_id, responsible_ids, consulted_ids, informed_ids, position, people: {user_id: name}}]}` in position order |
| POST | `/projects/{id}/raci` | `governance.manage` | `{activity, task_id?, accountable_id, responsible_ids[], consulted_ids[]?, informed_ids[]?, position?}`. Exactly one accountable and at least one responsible; one letter per person (the accountable may also be responsible); everyone on the project's staff team. At most 500 rows |
| PUT | `/projects/{id}/raci/{entryId}` | `governance.manage` | Patch; a list replaces the list |
| DELETE | `/projects/{id}/raci/{entryId}` | `governance.manage` | 204 |
| GET | `/projects/{id}/decisions` | `governance.view` | Paged, `?status`, newest number first. `{id, number, title, context, decision, rationale, impact, status, proposed_by, approver_ids, approvals: [{user_id, decision, comment, at}], decided_at, superseded_by, people: {user_id: name}, ...}` |
| POST | `/projects/{id}/decisions` | `governance.manage` | `{title, context?, decision?, rationale? (rich text), impact? (scope, schedule, cost, quality, other), approver_ids[]?}`. Numbered per project. With approvers it starts `proposed`; without, it is recorded `approved` |
| GET | `/projects/{id}/decisions/{did}` | `governance.view` | One entry |
| GET | `/projects/{id}/decisions/{did}/pdf` | `governance.view` | The decision, why it was taken, each approver's answer and a signature line per approver who has not rejected it, as a PDF |
| PUT | `/projects/{id}/decisions/{did}` | `governance.manage` | Proposed only (409 `decision_closed`). Changing the approvers clears the verdicts so far |
| POST | `/projects/{id}/decisions/{did}/decide` | `governance.view` and named as approver (403 `not_approver`) | `{decision: approve\|reject, comment}` (a rejection needs a comment). The first rejection rejects; the last approval approves. 409 `already_answered`. An approval keeps the approver's saved signature on their entry in `approvals` (`signature_version`, `signature_key`) |
| POST | `/projects/{id}/decisions/{did}/supersede` | `governance.manage` | Approved only. `{superseded_by?}` (another decision of the project) |
| DELETE | `/projects/{id}/decisions/{did}` | `governance.manage` | Proposed only |

### Events (outbox, `project.>`)

| Subject | Payload |
|---|---|
| `project.status_report.published`, `.unshared`, `.deleted` | `{project_id, report_id, title, status, period_start, period_end, rag_overall, client_visible}` |
| `project.status_report.shared` | Person-addressed, one per signed-in client in the share's transaction and one per invited client after the commit (address from marketflow, best effort), like the milestone review notice: notice payload plus `{report_id, report_title, rag_overall, period_start, period_end}`; invited clients carry `recipient_phone` and `member_id` and an empty `recipient_user_id` |
| `project.digest.weekly` | See Weekly digest. The aggregate is the recipient |
| `project.governance.role_changed`, `project.governance.raci_changed` | `{project_id, role_id or entry_id, role?, action}` |
| `project.decision.logged`, `project.decision.decided` | `{project_id, decision_id, number, title, status}` |

### Tables

Migration `20261117190000_sprint_7_governance_reporting.sql`: `project_status_reports` (unique
tenant, project, period start and end; index tenant, project, period end for the history; index
tenant, project, client visible, period end for the portal), `project_governance_roles` (tenant,
project, role), `project_raci_entries` (tenant, project, position), `project_decisions` (unique
tenant, project, number; tenant, status for the digest's open proposals) and
`project_digest_sends` (unique tenant, user, week). Report sections are JSON snapshots on the row:
a published report never changes when the project does.

## Platform: field keys

These routes back the Security keys page in projects-ui. They sit under `/api/v1/platform`, outside
any tenant, and only the platform owner (`is_platform_owner` in the token) gets through; a tenant
admin or superuser gets 403 `platform_owner_required`.

| Method and path | Body | Answer |
|---|---|---|
| `GET /api/v1/platform/field-keys` | none | 200, the key health card |
| `POST /api/v1/platform/field-keys/backup` | `{"otp_token"}` | 200, a JSON file download (`Content-Disposition: attachment`, `Cache-Control: no-store`) |
| `POST /api/v1/platform/field-keys/rotate` | `{"otp_token"}` | 202, the health card with the rotation started |

Backup and rotation need a fresh email code. I reuse auth-api's signed-in code flow: the page asks
auth-api to email the owner a code (`POST /api/v1/auth/otp/send`), trades the code for an
`otp_token` (`POST /api/v1/auth/otp/verify`, valid 10 minutes), and sends that token here. I check
it with auth-api's S2S `GET /api/v1/s2s/otp/validate` (the `authotp` client QA invitees already
use), which deletes it on first read, and the address it proves must be the owner's own. So each
code allows one backup or one rotation. Backup and rotation are POST so the token never sits in a
URL or an access log.

Errors carry a `code`: `otp_required` (400), `otp_invalid` (403), `otp_unavailable` (503),
`rotation_running` (409, the last rotation is still re-sealing), `not_configured` (409, no
`FIELD_ENCRYPTION_KEY`).

The health card:

```json
{
  "configured": true,
  "root_fingerprint": "1a2b3c4d",
  "current_key_id": "k9f8e7d6c5b",
  "current_fingerprint": "5e6f7a8b",
  "sealed_values": 12, "on_current": 9, "on_older": 3, "on_root": 1,
  "keys": [{"id": "k9f8e7d6c5b", "fingerprint": "5e6f7a8b", "status": "current", "created_at": "...", "values": 9}],
  "last_backup_at": "...", "last_backup_by": "owner@example.com",
  "last_rotated_at": "...",
  "rotation": {"state": "resealing", "key_id": "k9f8e7d6c5b", "started_at": "...", "resealed": 9, "failed": 0, "remaining": 3}
}
```

A fingerprint is the first 8 hex characters of the SHA-256 of the key. `rotation.state` is `idle`
(never rotated, values under the root), `resealing` or `done`.

The backup file holds the current and previous data keys in the clear (base64 of the 32 bytes),
each with its id, status and fingerprint, plus the root fingerprint, the sealed value format and
restore notes. It does not hold `FIELD_ENCRYPTION_KEY`. Every download writes a `field_key_audits`
row (who, when, key and root fingerprints) before the file leaves, and nothing in it is logged.

## AI assistant (sprint 10, 2026-11-17)

Five drafting helpers for project teams: a task breakdown from a brief, a status summary, risk
suggestions, effort estimates and smart search. Every answer is a draft. These routes never create
a task, risk, estimate or report; the person reviews the draft and saves what they accept through
the ordinary routes (`POST /projects/{id}/tasks`, `POST /projects/{id}/risks`, `PUT .../tasks/{taskID}`).

### How it runs and who pays

- **Models.** Every model call runs in marketflow-ai (Vera) through its generic task route
  `POST /api/v1/agent/run` with `no_tools: true` and `billable: false`, the same route ticketing-api
  uses for its summaries. I build the instructions and send only the fields a feature needs;
  marketflow-ai picks the model from its own provider settings and the providers' live model lists,
  fences the data as untrusted, masks emails and phone numbers, and returns figure and commitment
  review notes. No model id is named in projects-api. Config: `MARKETFLOW_AI_URL`, `AI_TIMEOUT`
  (17s, under the 20s write timeout), the shared `INTERNAL_SERVICE_KEY`.
- **Credits.** Every call is paid from the tenant's prepaid AI credits in subscriptions-api
  (`ai_credits`, the one ledger marketflow-ai, ticketing and notifications use). projects-api keeps
  no balance. The wallet is checked before the model runs (`GET /api/v1/s2s/credits/ai_credits/check`)
  and spent once after a usable answer (`POST /api/v1/s2s/credits/ai_credits/consume`) under the key
  `projects:ai:{feature}:{project or tenant}:{user}:{request key}`. A provider failure, a timeout or
  an answer that cannot be read spends nothing. subscriptions-api decides the exemption: only the
  platform owner's tenant is free for AI; the demo tenant pays like everyone else. Price:
  `AI_CREDITS_PER_CALL` (default 1, as in ticketing).
- **Retries.** Send `Idempotency-Key` (8 to 100 of `A-Z a-z 0-9 . _ : -`). A repeat of the same key
  returns the kept answer (Redis, 24 hours) with no model call and no charge (`credits.replayed`).

### Gating and permissions

subscriptions-api has no Projects AI plan code (`psProjectsBlock`), so the routes sit behind the
module gate (`project_management`, reads included) and the credits themselves. New codes:

| Code | Granted to | Allows |
|---|---|---|
| `projects.ai.add` | project manager, member (admin has all) | ask for drafts (spends AI credits) |
| `projects.ai.view` | projects admin | read the organisation's AI usage log |

Each draft route also needs the permission of what the draft becomes, and goes through membership
scoping (another project answers 404):

| Method and path | Also needs | Body |
|---|---|---|
| `POST /{tenant}/projects/{projectID}/ai/task-breakdown` | `projects.tasks.add` | `{"brief", "parent_task_id"?}` |
| `POST /{tenant}/projects/{projectID}/ai/status-summary` | `projects.projects.view` | `{"period_days"?}` (default 14, at most 90; the body may be empty) |
| `POST /{tenant}/projects/{projectID}/ai/risk-suggestions` | `projects.risks.add` | none |
| `POST /{tenant}/projects/{projectID}/ai/estimates` | `projects.tasks.view` | `{"task_ids": [...]}` (1 to 20 tasks of the project) |
| `POST /{tenant}/ai/search` | none | `{"query"}` (3 to 300 characters) |
| `GET /{tenant}/ai/usage?days=30&limit=50&offset=0` | `projects.ai.view` | none |

### What the model reads

Only data the caller may see, and only what the feature needs:

- the project's name, description (as plain text), status and dates; never the client, the owner
  or contact details;
- the budget and currency only in a status summary, and only for a caller holding
  `projects.financials.view` on a plan with `budget_tracking` (`includes_financials` says so);
- task titles, priorities, dates and estimates, milestone names and dates, open risk titles and
  scores, in a fixed number of queries whatever the project size (counts are grouped queries, lists
  are capped at 10);
- for search: the caller's own projects (membership scoped) and, with `projects.tenders.view`, the
  tenant's tenders (title, client organisation, status, deadline, a short description), at most 20
  of each kind, keyword matches first. No tender value is sent. With nothing to rank the answer is
  empty and nothing is spent.

Model text comes back as plain text (any markup is dropped) with lengths capped; priorities,
categories, scores, health and confidence are normalised to the allowed values; estimates and
search results are kept only for the tasks and candidates that were sent.

### Answers

Every answer carries `credits` (`charged`, `exempt`, `replayed`) and marketflow-ai's review
(`review_notes`, `tainted`, `stopped_early`). Drafts carry `"draft": true`.

```json
{"draft": true, "project_id": "...", "parent_task_id": null,
 "tasks": [{"title": "Audit current site", "description": "...", "priority": "high", "estimated_hours": 6}],
 "review_notes": [], "tainted": false, "stopped_early": false,
 "credits": {"charged": 1, "exempt": false, "replayed": false}}
```

The status summary is shaped for the status report editor (sprint 7), which can call it to prefill
a draft's narrative without any change to the status reports module:

```json
{"draft": true, "project_id": "...", "period_from": "...", "period_to": "...",
 "health": "at_risk", "summary": "...", "accomplishments": ["..."], "next_steps": ["..."],
 "issues": ["..."], "includes_financials": false, "credits": {...}}
```

Risk drafts: `{"risks": [{"title", "description", "category", "likelihood": 1-5, "impact": 1-5, "mitigation"}]}`.
Estimates: `{"estimates": [{"task_id", "title", "current_hours", "estimated_hours", "confidence", "reasoning"}]}`.
Search: `{"query", "results": [{"kind": "project|tender", "id", "title", "status", "reason", "rank"}]}`.

### Errors

| Status | `code` | Meaning |
|---|---|---|
| 402 | `ai_credits_exhausted` | the wallet refused; `reason` is `insufficient_credits`, `no_subscription` or `service_not_activated`. Nothing ran. |
| 503 | `ai_credits_unknown` | the wallet could not be read, so the AI did not run (fail closed) |
| 503 | `ai_unavailable` | marketflow-ai gave no usable answer; nothing was charged |
| 422 | `validation_error` | an empty brief, a bad period, no or too many task ids, a short query |
| 404 | `not_found` | a project or task the caller may not see |

### Usage log

Every request writes one `ai_usages` row (tenant, user, project, feature, `completed`, `refused` or
`failed`, the reason, the credit key, credits charged, exempt, replayed, tokens). No prompt or
answer text is kept. `GET /ai/usage` answers per-feature totals for the period (calls, completed,
credits, tokens; one grouped query) and one page of rows, newest first.

### Tables

`ai_usages` (migration `20261117200000_sprint_10_ai_usage.sql`), indexed on
`(tenant_id, created_at)` and `(tenant_id, feature, created_at)`.

### Not built

pgvector semantic search and embeddings (US-10.1) and tender recommendations from past wins
(US-10.2) need an embeddings route in marketflow-ai and a vector column; smart search ranks keyword
and recent candidates with the model instead. Automated risk alerts and a predictive health
dashboard (US-10.3) are left for later; risk suggestions are on demand.
