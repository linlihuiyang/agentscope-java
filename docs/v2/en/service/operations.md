---
title: "Operations, recovery, and troubleshooting"
zh_link: /v2/zh/service/operations
---

<Note>
This is preview documentation. The official release is not yet available.
</Note>

A recoverable backup includes the database, workspaces, artifacts and the keys needed to decrypt stored credentials.

## Docker backup

Schedule a maintenance window. Stop the four application components while leaving PostgreSQL running:

```bash
docker compose stop gateway scheduler data control
mkdir -p backup
chmod 700 backup
docker compose exec -T db pg_dump -U agentscope -d agentscope -Fc > backup/database.dump
```

Use your volume-backup tool to snapshot the `workspaces` and `artifacts` volumes. Save `.env`, `SERVICE_VERSION`, image digests and snapshot time. Store backups on protected persistent storage outside the installation directory. Confirm that database and file snapshots belong to the same maintenance window before restarting applications.

```bash
docker compose up -d --wait --wait-timeout 600
```

Kubernetes also requires database backups and PVC snapshots. Follow the storage provider's snapshot procedure and preserve a protected copy of the configuration Secret.

## Upgrade

Read the release's migration and compatibility notes and rehearse against a test copy first. After backing up, update `SERVICE_VERSION` in Docker's `.env`, pull images and recreate containers. For Helm, upgrade using the specific Chart version.

Go runs product and runtime migrations on startup; Java currently updates schema through Hibernate. Rolling back images does not establish that an older version can read a newer schema.

Managed Session event writers use `builder_session_event_sequence` to allocate sequences and `builder_session_event_identity` to serialize immutable event IDs within the event transaction. Hibernate creates these tables with `ddl-auto=update`. If you manage schema explicitly (`validate` or `none`), create them in the configured Dataplane schema before starting the updated writers:

```sql
CREATE TABLE builder_session_event_sequence (
    session_id VARCHAR(64) NOT NULL PRIMARY KEY,
    next_seq BIGINT
);
CREATE TABLE builder_session_event_identity (
    event_id VARCHAR(64) NOT NULL PRIMARY KEY,
    session_id VARCHAR(64),
    event_row_id BIGINT
);
CREATE INDEX ix_session_event_identity_session
    ON builder_session_event_identity (session_id);
```

Stop all old event writers during this upgrade; do not mix replicas using `MAX(seq) + 1` with replicas using the counter. Existing transcripts initialize their counter and identity references on first use; large transcripts may take longer on that first write. Include both tables in backups. Transcript clearing removes its events and identity references and resets its counter in one transaction, retaining the counter lock row. Do not delete or reset these records independently of their event logs.

Ordinary event appends, transcript clearing, and deleted-session purging start `READ_COMMITTED` transactions when no caller transaction exists. They join an existing transaction without changing its isolation level or rollback behavior. Command appends require an existing caller transaction. On MySQL, a caller using `REPEATABLE_READ` can still retain range locks during clearing and delay unrelated session writes; use `READ_COMMITTED` for enclosing transactions that need to avoid that contention.

If a native export cursor acknowledgement fails after SQL commits, the command remains successful and the service logs the pending acknowledgement. Periodic export repair replays the immutable events and advances the cursor after storage recovers.

## Recover

Stop application writes before data recovery. Restore into an independent empty database, restore matching workspace and artifact snapshots and the original Vault key, then start the component versions corresponding to the backup. Do not point `pg_restore --clean` at a live application database.

For a newly created recovery database:

```bash
pg_restore --no-owner --no-acl --dbname="$RESTORE_DATABASE_URL" backup/database.dump
```

After restoring into a new database on the same PostgreSQL instance, set `POSTGRES_DB` in Compose `.env` to its name and start with the original keys and matching file snapshots. The database container initializes databases only when its data directory is empty; create a recovery database explicitly on an existing instance.

## Verify recovery

Check administrator login, existing Agents and Session history, workspace files, Vault decryption, runtime connectivity and a new small task. Task and Issue acceptance state should match the backup point.

A backup is qualified only when database, files and keys recover together. Plan maintenance windows for this single-replica installation.

## Check recovered services through APIs

Read existing resources before submitting a clearly new test task:

| Check | API |
| --- | --- |
| Agents and bindings | `GET /api/v1/agents`, `GET /api/v1/agents/{id}/bindings` |
| Session configuration | `GET /api/v1/agent-sessions/{sessionId}` and its frozen target |
| Existing business results and UI | `GET /api/v1/agent-sessions/{sessionId}/turns/{turnId}`, `GET .../{id}/snapshot` |
| Orchestration and actual attempts | `GET /api/v1/orchestration-runs/{id}/graph`, `GET /api/v1/execution-attempts/{id}` |
| Notification and automation | Inspect original Webhook/Automation delivery records and deduplication state |

Use the original invocation ownership credentials or authorized platform identity. Recover Turn data, native Managed logs, workspace files, and encryption keys together. Expired event cursors require a fresh snapshot, not resubmission of completed work. See [API reference](/v2/en/service/api-reference).

## Reopen service after recovery

Keep scheduled rules and external traffic controlled while verifying login, history, files and credentials with test work. Confirm Runtime Hosts reconnect before restoring schedules and application traffic. Restoring a snapshot does not undo external messages or writes made after it; reconcile idempotency records and unfinished work before rerunning.

## Use fixed cases for upgrade regression

Before upgrading, retain the fixed request, source versions, and acceptance results from the [CRM proposal case](/v2/en/service/cases/in-product-delivery). Repeat the call in an isolated restored environment. Model wording may differ; compare these facts and persistent records:

| Check | Evidence |
| --- | --- |
| Source recovery | All three inline sources and versions match; separately verify reads if production uses Memory |
| File recovery | Previous Artifacts download and match the recorded content |
| New work | A new Turn / Run completes with correct sources and no unsupported capability promises |
| History | Previous Turns, events, artifacts, and application acceptance records remain readable |
| Host and scheduling, if used | Run code repair or recurring research against test targets and inspect linked records |

Record versions, backup batch, inputs, execution IDs, and differences. Validate credentials through the integrations that use them; the knowledge-only case has no external credential and cannot establish that Vault decryption works.

## Observe token usage and estimated cost

Open **Usage & cost** to inspect input, output, total tokens, model calls, known estimated token cost and cost coverage by time range and top-level Agent. An Agent total includes its descendants once per model call. Select an Agent to inspect execution nodes and individual usage facts. The value is an operational estimate from reported usage and configured prices, not a provider invoice; it excludes non-token charges, tax, discounts and currency conversion.

Each usage fact records the Provider and Model resolved for the model call, together with the model configuration reference (`modelConfigRef`) when a declarative Agent supplied one. Product Managed Agents resolve their model through the ModelRegistry, so their `modelConfigRef` stays empty and they are priced through the real Provider + Model fallback. The platform never invents a configuration reference and never reads a live provider price or invoice. Model distribution groups facts by `modelConfigRef`, or by `provider` and `model` when no configuration reference exists, so the same configured prices can be checked from every drill-down view.

Administrators configure prices under **Model prices**. Rates are per million tokens. An exact model-configuration price takes precedence over a Provider + Model fallback price, and a Tenant override takes precedence over the platform default at the same match level. Cached input and cache-creation rates fall back to the ordinary input rate when omitted. Zero is a valid free price. Every save creates an immutable version selected by the model call's start time, so later edits do not rewrite historical charges. Creating a version also reprices facts that were previously `unpriced`; if that repricing fails, the new version is kept and `POST /api/v1/model-prices/reprice` provides a retry without deleting the version. The retry reprices all tenants by default, matching a platform-wide price creation; pass `?tenant=<id>` to restrict it to one tenant.

Known cost includes only `priced` facts. Read cost coverage together with the amount: 80% means eight of ten finished model calls are priced, not that the displayed amount is the complete total. `partial`, `unpriced`, `usage_unavailable`, and `usage_invalid` identify why other facts are excluded. A numeric zero explicitly reported by a provider differs from a field that was not reported. USD and CNY amounts remain separate rather than being summed.

A model call is recorded as running before it reaches a terminal completed, failed or cancelled state. A terminal status is authoritative even when `endedAt` is missing, and a late start event can fill in missing metadata but cannot reopen a finished fact. Running calls are reported separately from finished calls and are excluded from the cost-coverage denominator, so a page that still shows running work has not yet reached its final known cost.

External sources that cannot provide a model-call or Attempt identifier may be recorded at Session granularity. Managed work must not be downgraded to a Session aggregate and presented as a single model call. The fact's `granularity` and `reportedFields` make that limitation visible, and roots that cannot be resolved are shown as `unattributed`. Session- or Attempt-level facts do not inflate model-call coverage; when a denominator is not meaningful, cost coverage is reported as unavailable rather than as zero.

Usage projection is asynchronous. The `as_of` value shows its data watermark; a stopped projector does not block ordinary Agent execution. After resolving the Control Plane or database problem, the projector resumes from its durable cursor and can price previously unpriced facts when a matching version becomes available. Fact pages use a separate stable ID cursor: pass `afterId` and `limit`, then continue from the returned `nextAfterId` while `hasMore` is true. Fact ID allocation, commit and cursor reads are serialized, so a fact that commits later with a lower ID cannot be skipped by a cursor that has already advanced. If a cursor is lost, or if the time range, Agent, scope or filters change, restart from the first page instead of replaying a stale `nextAfterId`. Session Budget admission remains a separate path in this release: Console price changes do not silently change existing budget configuration or enforcement.

Drill-down requests share one set of filters. `scope=direct` counts only the selected Agent or node, while `scope=inclusive` counts that root or node plus its whole subtree with every fact counted once. Selecting an execution node sends `nodeId`, which is subtree aware; `executionNodeId` remains an exact-equality filter on that single node. `GET /api/v1/usage/models`, `GET /api/v1/usage/sessions` and `GET /api/v1/usage/invocations` all accept `agentId`, `scope`, `nodeId`, `sessionId` and `invocationId`, so choosing a Session, Invocation or node re-issues every aggregation with the same filters. The Agent tree endpoint returns `directSummary`, `inclusiveSummary` and per-node totals computed on the server, not totals recomputed from the loaded fact page. The Agent drill-down currently covers all recorded usage for that Agent and does not inherit the overview's time range.

The corresponding endpoints are `GET /api/v1/usage/summary`, `GET /api/v1/usage/timeseries`, `GET /api/v1/usage/agents`, `GET /api/v1/usage/models`, `GET /api/v1/usage/sessions`, `GET /api/v1/usage/invocations`, `GET /api/v1/usage/agents/{agentId}/tree`, and `GET /api/v1/usage/facts`. Administrators can use `GET` and `POST /api/v1/model-prices`, plus `POST /api/v1/model-prices/reprice`. Access follows the existing Tenant, Namespace and resource permissions.

<span id="troubleshooting"></span>

## Collect component logs

```bash
docker compose logs --tail=200 control data scheduler gateway
kubectl -n agentscope logs deployment/service-agentscope-control --tail=200
kubectl -n agentscope describe pod POD_NAME
```

Gateway health does not verify model or tool execution. Inspect Dataplane for Managed Session failures, Scheduler for channel/Worker scheduling, and Control for product Automations, resources, accounts and orchestration. Hosted provider failures also need the machine's daemon logs.

## Restarting did not reset the administrator password

This is expected. `CONTROL_PLANE_BOOTSTRAP_PASSWORD` applies only to an empty account table. Change existing passwords through Profile or administrator account management rather than regenerating `.env`.

## Vault decryption fails

Check that recovery preserved the original `BUILDER_VAULT_MASTER_KEY` and that all components use the same value. Restore matching configuration and data before trying to replace keys.

## Work arrived but no final result

Inspect the Run, Node and latest Attempt from Issue Executions, not just the last message. Check dependencies, approvals or signals for waiting, missing input for blocked, and errors/partial artifacts for failed. Inbox Request changes does not start execution. Verify task reporting for External adapters and provider exit/reporting for Hosted work.

## Repeated Webhook or Session requests

Query the existing Delivery/Turn first. Reuse the same key and content for the same logical request; assign a new key only to new work. Check trigger event filters, authentication and schemas. After SSE disconnects, query the returned statusUrl before resubmitting.

## Diagnose unified service API calls

Save the Session ID, Turn ID, idempotency key, and error code. Read `/api/v1/agent-sessions/{sessionId}/turns/{turnId}` for task status, then that Turn’s `/snapshot` and `/capabilities` for saved results and available commands.

| Symptom | Check |
| --- | --- |
| No key after Session creation | Create a credential under an Application with explicit targets and scopes |
| 401/403 | Credential target grants, Application status/scopes, and designated approver identity |
| 409 | Resource version, reused key with changed input, incompatible target, or active Conversation conflict |
| Accepted input has no visible effect | Query the command receipt; acceptance does not mean model consumption |
| SSE 410/cursor_expired | Replace the UI from a fresh snapshot and resume after as_of without resubmitting work |
| A member finished but the call is active | Inspect Turn and steps, not just member output |
| Resume unavailable | Respect available_commands; backend support differs and public checkpoint restore is unavailable |

`/api/v1/events` is a WebSocket refresh notification, not durable Turn SSE. See [Unified service API](/v2/en/service/service-api).

## Agent API and SSE

The following applies to native Managed sessions.

Keep the session ID, turn ID, latest event ID, HTTP status and sanitized error. Distinguish the page connection, task execution and context recovery:

| Symptom | Action |
| --- | --- |
| Refresh shows only a suffix or loses tools produced while away | Render snapshot.items/tools first, then stream after as_of; a cursor alone cannot rebuild UI state |
| Stream closes and task status is unclear | Read turns/{turn} or snapshot; disconnect neither cancels nor calls for a new turn |
| Task stays running after run.ended / item.completed | Wait for the target turn outcome; an attempt, message or tool is not the whole task |
| 400 / 409 cursor error | Verify session scope and reload snapshot; never parse or increment cursors yourself |
| Resource pagination returns 410 | Restart from its first page; resource-page cursors are not SSE cursors |
| Answer submitted but the tool does not continue | Read required_actions and GET turns/{turn}/actions; accepted is receipt, rejected requires checking reason and pending |
| Steer returns 409 | The task may have ended or closed input; reread status, and use a new turn for a separate question |
| Checkpoint restore returns 409 | Resolve open tasks, actions, pending inputs and unknown tool outcomes; restoring does not undo external operations |
| Cost is incomplete or budget blocks execution | Inspect unpriced calls, usage and pricing in usage/budget; adjust limits and explicitly resume as task state permits |
| No webhook received | Check allowed hosts, registration time, event filters and deliveries; fix the receiver before retrying a paused webhook |
| Heartbeats but no text | Check task, tool and model state; deltas may be unavailable. If content arrives in bursts, inspect proxy buffering |

See [Sessions and tasks](/v2/en/service/session-event-log) and [SSE replay](/v2/en/service/sse-events). Applications retain Sessions, Turns, and cursors without managing internal runtime identity mappings.

## Updating Control Plane naming

The Go component lives in `agentscope-service/service-controlplane` and its server binary is `service-controlplane`. When updating an existing installation, update build paths, startup commands, deployment manifests, and environment variables together. Control Plane configuration uses the `CONTROL_PLANE_` prefix; HTTP clients use `CONTROL_PLANE_HTTP`, while the CLI and Runtime Host use `CONTROL_PLANE_URL`. The CLI is `as` and the Runtime Host executable is `agentscope-runtime-host`. Use the environment templates shipped with the same Service version to avoid combining old configuration with new binaries.

The Java integration is `agentscope-extensions-controlplane`, with `io.agentscope.extensions.controlplane.ControlPlane` and `ControlPlaneConfig`. The Python distribution is `agentscope-service-sdk`, imported as `agentscope_service`; the DSH plugin is `@agentscope-service/dsh-controlplane`. Update dependencies and imports before redeploying connected agents. If you customize journal paths, Helm resource names, or Console preferences, migrate those local settings as part of the upgrade. Database schemas and the ASDP `agentscope.protocol.v1` wire contract keep their existing identities.
