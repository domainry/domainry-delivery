# HTTP API v1

All Tenant routes require `Authorization: Bearer ...`. Identity middleware
resolves the principal and Tenant; command JSON cannot declare an actor.
In SaaS mode, the embedded external Identity Bridge validates that bearer token
with Verdent Passport. `GET /auth/external/session` provisions (on first
access) and returns the verified user's personal Tenant. Deck uses that
server-issued `tenant_id` for subsequent Tenant routes; neither Deck nor
request JSON may choose it.

The public bridge discovery endpoints are `GET /auth/external/config` and
`GET /auth/external/client.js`. `GET /auth/external/session` is authenticated.
Delivery stores no Verdent password and issues no replacement browser session.
Errors contain a stable code, localized presentation message, and optional
details. Supported locales are `en`, `zh`, `zh-hant`, `ja`, `ko`, `es`, `pt`,
`fr`, `de`, `it`, `tr`, and `ar`.

All instant fields named `*_at` are integer UTC Unix milliseconds in both
requests and responses. `target_date` is a date-only business value and
remains a string. User interfaces format instants in the user's timezone.

## Discovery

```text
GET /healthz
GET /api/v1/delivery/descriptor
GET /api/v1/tenants/{tenant_id}/session
```

## Product and Feature

```text
GET  /api/v1/tenants/{tenant_id}/products
GET  /api/v1/tenants/{tenant_id}/products/{product_id}
GET  /api/v1/tenants/{tenant_id}/products/{product_id}/agent-context
POST /api/v1/tenants/{tenant_id}/products/{product_id}/commands
POST /api/v1/tenants/{tenant_id}/products/{product_id}/delivery-runs/{delivery_run_id}
```

The Feature archive is scoped under the same Product and Tenant:

```text
POST   /api/v1/tenants/{tenant_id}/products/{product_id}/features/{feature_id}/messages
GET    /api/v1/tenants/{tenant_id}/products/{product_id}/features/{feature_id}/messages?cursor={message_id}&limit=100
POST   /api/v1/tenants/{tenant_id}/products/{product_id}/features/{feature_id}/attachments
GET    /api/v1/tenants/{tenant_id}/products/{product_id}/features/{feature_id}/attachments
GET    /api/v1/tenants/{tenant_id}/products/{product_id}/features/{feature_id}/attachments/{attachment_id}
DELETE /api/v1/tenants/{tenant_id}/products/{product_id}/features/{feature_id}/attachments/{attachment_id}
POST   /api/v1/tenants/{tenant_id}/delivery-runs/{delivery_run_id}/acceptance-attachments
GET    /api/v1/tenants/{tenant_id}/delivery-runs/{delivery_run_id}/acceptance-attachments/{attachment_id}
DELETE /api/v1/tenants/{tenant_id}/delivery-runs/{delivery_run_id}/acceptance-attachments/{attachment_id}
```

Message writes contain `client_id`, `device_id`, `expected_revision: 0`,
`turn_id`, `role` (`user` or `assistant`), original `text`, and
`attachment_ids`. Attachment uploads are JSON with `client_id`, `device_id`,
`expected_revision: 0`, `filename`, and base64 `data`; removal contains
`client_id`, `device_id`, and the attachment's `expected_revision`. Downloads
return attachment metadata plus base64 `data`. A removal hides the attachment
from the active list but keeps the original bytes readable for historical PRD
citations.

Acceptance screenshots use the same bounded immutable object-storage contract
but a DeliveryRun-scoped metadata namespace. A client uploads one PNG as
base64 before `acceptance.bug.report`, submits only the resulting
`attachment://{attachment_id}` reference, and QA downloads the image through
the authenticated DeliveryRun endpoint. Screenshot bytes never enter the
DeliveryRun JSON, acceptance event stream, or SQL BLOB columns.

Delivery records the owner type and ID separately. A Feature and a DeliveryRun
may have the same ID. A Feature name beginning with `acceptance-` is still a
Feature. A screenshot also belongs to the executable build under review at
upload time. Rebuilding the same source starts a new attachment context for
bug reports. Upload a new screenshot with a fresh `client_id`. Prior images
remain readable through their original run for historical review. Retrying an
already recorded report with the same command returns its original receipt.

Product commands come from the typed command catalog:

- `product.create`, `product.delete`, `product.restore`
- `product.engineering.prepare.start`,
  `product.engineering.prepare.complete`
- `product.engineering.foundation.started`,
  `product.engineering.foundation.completed`,
  `product.engineering.foundation.failed`
- `feature.discovery.open`, `feature.discovery.replace`, `feature.delete`, `feature.confirm`, `feature.rebase`
- `feature.delivery.start` through the DeliveryRun creation endpoint

Engineering preparation starts only after at least one Feature revision is
confirmed and freezes those exact revisions as the initial Foundation scope.
One full-stack Engineer establishes the visual direction, Shell, routes, typed
HTTP contract, initial Model, capability owners, and module/SaaS deployment
choices, then submits them together with `product.engineering.prepare.complete`.
The bounded, content-addressed result opens the one-time Foundation installation
to the system. A failed installation either retries the same immutable input or
returns to the same Engineer preparation loop, so an engineering error never
becomes a user-owned recovery state.

Feature confirmation freezes the complete discovery and specification as one
immutable FeatureRevision against its exact ProductRevision baseline. Starting
a run rejects stale baselines rather than silently rebasing the requirement.
Only a draft Feature can be deleted. Deletion removes it from the active Product
aggregate while retaining its archived conversation messages and original
attachments for source traceability.

## DeliveryRun

```text
GET  /api/v1/tenants/{tenant_id}/delivery-runs?product_id={product_id}
GET  /api/v1/tenants/{tenant_id}/delivery-runs/{delivery_run_id}
GET  /api/v1/tenants/{tenant_id}/delivery-runs/{delivery_run_id}/agent-context
POST /api/v1/tenants/{tenant_id}/delivery-runs/{delivery_run_id}/commands
```

Agent commands:

- `delivery_unit.implementation.complete`
- `product_revision.record`
- `quality.record`
- `acceptance.bug.triage`
- `release_checks.replace`, `release_check.record`

Trusted system commands:

- `delivery_unit.verify`
- `delivery_unit.gap.report`
- `acceptance.environment.ready`
- `acceptance.bug.fix.ready`
- `release.deploy_result`, `release.reissue`

Human commands:

- `acceptance.bug.report`, `acceptance.bug.resolve`, `acceptance.bug.reopen`
- `acceptance.confirm`
- `release.prepare`, `release.approve`, `release.reconcile`

For `acceptance.confirm`, send the reviewed `git_revision` and a nonempty
`note`. The optional `effort` object records what the human acceptor reports
for this decision. Supply at least one of `business_minutes`, `ai_repair_minutes`,
`engineer_interventions` (count), or `engineer_minutes` as an unsigned 32-bit
integer. Omit unknown values. Zero means a measured zero. Delivery stores
these values on the corresponding `acceptance_confirmed` event alongside its
actor, time and revision. They do not grant approval or affect release gates.

For `release.deploy_result`, the trusted adapter reports `smoke_passed` when a
temporary SQLite deployment passes its authenticated readiness check. Supply
the release ID, environment and provider receipt without a launch URL. This
closes the attempt and leaves the run in the release stage. It creates no
installation. A manual deployment needs a new provider receipt and the current
release gates. An existing live release cannot be replaced by a smoke result.

Retry an interrupted submission with its original `client_id`, revision and
payload. A new deployment or inspection needs a fresh receipt across all
releases in the same DeliveryRun. Reusing a provider receipt or a manual
`review_ref` returns `deployment_receipt_reused`. Reuse involving a temporary
check returns `deployment_smoke_receipt_reused`.

An explicit `unpublished` result must identify the last successful deployment
being removed, with the same environment and receipt and no launch URL.
Removing it preserves the installed ProductRevision. A subsequent deployment
of the same release needs a new provider version and receipt.

For a failed deployment with `failure_kind=source`, the adapter supplies
`failure_owner`, `delivery_unit_id` and the build diagnostics. Delivery opens
repair tasks for that unit and clears the previous release checks. When the
repaired revision passes QA, the same review reopens. Wait for a new preview
of that revision, repeat any outstanding human retests and obtain a fresh
`acceptance.confirm`. The previous decision, attachments and effort remain in
the review history. After new checks pass, `release.reissue` can retain the
approved release target. A platform failure on unchanged code does not open
a source repair.

For a source repair, submit a corrected snapshot and bind every implementation
evidence reference to it with `workspace:<revision>#evidence:<path>`. Delivery
rejects the failed revision and references to a different revision with
`deployment_repair_revision_invalid`. If integrated verification returns the
fix before the next executable is recorded, the original deployment repairs
reopen alongside the verification gaps. Each item retains its earlier evidence.
The next implementation submission appends evidence to all reopened items.
After a new executable is recorded, a subsequent QA defect has its own repair.

Read-only consumers can verify a `cloud_deployment` repair against the original
source failure. For each error, join the routed `failure_owner` (currently
`engineer`), diagnostic `code`, `category` and `path` in that order with one NUL
byte between UTF-8 fields. Delivery trims the fields and rejects embedded NULs.
The lowercase hex SHA-256 of the result is the item's `source_id`. Its ID is
`<delivery_unit_id>:repair:implementation:cloud_deployment:<source_id>`.
Repeated messages with the same identity map to one item. The diagnostic
layer, message and remediation do not participate in this identity. Use the
failed deployment attempt ID to distinguish separate occurrences.

Use `release.reconcile` only for an unresolved `unknown` attempt. Supply
`release_id`, `outcome` (`success` or `failure`) and a nonempty `receipt_ref`
for the inspection. The attempt stores this reference as `review_ref` and
retains the original provider `receipt_ref`. Success requires the current
code, model, QA, acceptance, release checks and environment to match. Include
`launch_url` if the provider omitted it. A recorded URL cannot be redirected
by the inspection. Failure clears the launch URL.

The server projection is authoritative for `available_actions` and
`release_gates`. Clients must reread it immediately before a mutation and must
not reproduce the state machine.

Delivery creates one implementation item and one trusted verification item for
each DeliveryUnit. The full-stack Engineer chooses the internal work order from
the confirmed Journey, current Product source, installed capabilities, and the
latest diagnostics. Delivery records the coarse authority boundary and evidence;
it does not persist interaction/model/frontend/backend substages.

`delivery_unit.gap.report` preserves the failed verification evidence and
returns the same Journey to its full-stack Engineer. It does not create a
frontend/backend owner state. The Engineer decides the repair order from the
diagnostics and current source, then resubmits the integrated revision.

The two DeliveryUnit boundaries are intentionally coarse: adaptive full-stack
implementation and trusted integrated verification. Model checks, contract
checks, and real Runtime Journeys run inside verification; they are not
separate Agent phases.

`delivery_unit.gap.report` must name the current integrated revision. Each
evidence reference must match `workspace:<revision>#evidence:<path>`.
A stale report returns `delivery_unit_integrated_revision_conflict`. A mixed
set of references returns `delivery_unit_evidence_invalid`. Both leave the
current implementation in verification.

`delivery_unit.gap.report` preserves unaffected completed work and its
evidence. Delivery derives stable repair identities from the routed diagnostic
owner, code, category, and path, then creates or reopens only internal repair
items in the owning phase. A repeated failure for the same diagnostic reuses
the existing repair item. For both verification and deployment, its detail
keeps each distinct diagnostic and suggested correction in report order.
Identical findings appear once in the task. The original gate or deployment
attempt keeps the submitted diagnostic list. Reopening the same task replaces
its current findings and preserves its implementation evidence. Delivery
revalidates the owning phase and affected downstream gates.

## QA submissions and repairs

Submit `quality.record` only for a case listed in the current
`available_actions`. The integrated revision needs its own recorded executable
before QA can begin. The server returns `delivery.quality_revision_conflict`
if the executable and the verified source do not match. A new command for
a passed case, a case outside the current repair scope, or a completed
historical check returns `delivery.quality_case_not_pending` while testing
or reviewing. A blocked case remains pending. On a lost response, retry the
original command with its original `client_id` to recover the saved receipt.

For a `quality_case` or reproduced `acceptance_bug`, submit a changed
revision and bind every implementation reference to that revision with
`workspace:<revision>#evidence:<path>`. Reusing the failed source or proofs
from another revision returns `delivery.quality_repair_revision_invalid`.
If integrated verification rejects an implementation, the originating task
reopens alongside the new diagnostic. Each submission keeps its own evidence.
The rejected implementation has no executable or QA pass of its own.

## Business retests

For `acceptance.bug.triage`, send the evidence for this QA check only.
Both `reproduced` and `not_reproduced` require at least one distinct
`workspace:<candidate revision>#evidence:<path>` reference. Obtain the
candidate from the active review. The report already owns the screenshot.
Do not copy the issue's cumulative `evidence_refs` into a new command.
Stale, mixed, duplicate or screenshot-only references return
`delivery.acceptance_bug_triage_invalid` before the issue changes state.

A reproduced acceptance bug appends one immutable test case with ID
`T-<bug ID>`. Reopening and reproducing the same issue reuses its case and
repair item. The original frozen scenarios stay in order. A change to a
delivery unit requires fresh QA for the affected feature, including its
bug-specific cases. Already passing cases from unaffected units remain scoped
to their original verification.

After independent QA, the system records `acceptance.bug.fix.ready` and
registers the new environment. Until the handoff completes, user decisions
cannot target the previous environment. A pending retest follows the new
candidate even when QA could not reproduce the original report. A business
acceptor may use `acceptance.bug.resolve` or `acceptance.bug.reopen` on a case
ready for retest. Only the business acceptor may confirm after all reports have
been resolved. Clients must use the latest projected actions and revision.

## Command envelope and replay

```json
{
  "client_id": "0199...",
  "expected_revision": 7,
  "type": "delivery_unit.implementation.complete",
  "payload": {}
}
```

Every write requires `client_id` and `expected_revision`. The command
fingerprint includes the authenticated actor, command, canonical payload,
Tenant and resource identities from the URL. An exact retry returns the
original terminal receipt. Reusing the ID with any changed fact fails;
optimistic revision conflicts return HTTP 409 with the actual revision.

A successful deployment result includes the trusted provider receipt, exact
environment and an absolute HTTP(S) `launch_url`. Installation is part of the
same transaction that commits the live run and new ProductRevision.
