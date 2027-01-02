# Deck and Delivery integration

Deck executes PM, RD, QA and OP as local roles in its embedded runtime. Those
roles propose typed Delivery commands; they are not independent services and a
prompt never grants authority. Rust orchestration rereads the current Delivery
projection, checks `available_actions` and revision, then submits a closed Rust
command DTO that mirrors the independent Delivery SDK contract. Dynamic Agent
tool input is strictly decoded into that DTO before HTTP; TypeScript is
presentation-only.

## Source ownership

Delivery backs up the original user and PM messages and the original Feature
attachment bytes. Deck owns the local PM/RD/QA/OP runtime; no remote Agent
service is involved. Delivery also owns Feature decision identity/state and
freezes immutable lineage values:

- `conversation_id` and `run_id`;
- the optional `before_step` boundary;
- canonical `source_ids`;
- exact `decision_ids`.

Delivery never accepts a local path or stores attachment bytes in a database
BLOB. Deck uploads original files to Delivery before starting a PM turn, and
archives the user's original message with those attachment IDs. Delivery
returns stable `conversation://` and `attachment://` source identities. The PM
runtime reads the files as business input and attaches relevant source IDs to
changed PRD records. Deck archives each PM reply and keeps an account-scoped
local outbox for retrying failed message saves with the same `client_id`.

The message POST echoes `client_id` only to the sender. Delivery returns the
original receipt and timestamp on replay within the same Tenant, Product
and Feature. A different author, device, turn, role, text or attachment
sequence with that ID returns `idempotency_key_reused`. Shared message
history omits the client ID. Deck checks the signed-in tenant and user
before each send and removes an outbox entry only after the receipt matches
the saved event. Retrying the archive does not start a new PM turn.

Delivery verifies cited messages and attachments in the same Tenant,
Product and Feature before `feature.discovery.replace` commits. Feature
confirmation copies the lineage into the immutable FeatureRevision.

User-acceptance screenshots are separate DeliveryRun-scoped remote
attachments. Deck captures a PNG, uploads its base64 bytes to Delivery object
storage, and records only an `attachment://` reference in the AcceptanceBug.
Before automatic QA triage, Deck downloads and checksum-verifies that exact
remote object and supplies it to the Agent as native image input. A local cache
is disposable and is never the authoritative evidence copy.

Every archive write records both an operation `client_id` and a persistent
installation `device_id`. Delivery timestamps are UTC Unix milliseconds; Deck
formats them in the user's local timezone.

## Delivery lifecycle

1. PM updates one mutable Feature discovery workspace and distinguishes user
   facts, inference, conflicts, assumptions, options and explicit decisions.
2. A human confirms the ready workspace into an immutable FeatureRevision.
3. RD starts one DeliveryRun from the exact installed ProductRevision baseline.
4. DeliveryUnits progress through interaction, model, backend, frontend,
   contract/gap and journey phases. The verification adapter submits typed
   Plane-guide evidence for one clean Git revision.
5. RD records the executable ProductRevision candidate. QA and human business
   acceptance bind to that same revision.
6. OP configures release checks; trusted deployment infrastructure records the
   original provider attempt and reconciles unknown outcomes when necessary.
7. A successful release atomically appends ProductStory + ProductDefinition as
   the next ProductRevision, advances current revisions, installs the Feature
   and completes the run.

Quality or acceptance failure routes back to a concrete DeliveryUnit phase.
Fixes require a new integrated Git revision, which invalidates the old evidence.

## Authority

- Agent actors can perform only catalog actions projected for agents.
- Feature confirmation, acceptance and release ownership require an
  authenticated human with the relevant assignment.
- Runtime verification and deployment evidence require a trusted system
  principal with `delivery_deployment.record`.
- Identity is resolved server-side; callers cannot declare actor kind,
  permissions, Tenant, state or status.
