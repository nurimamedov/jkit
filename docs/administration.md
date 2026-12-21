# Jenkins administration

Use the measured wrapper in ALPHA/BETA workspaces. Direct clients use
`jkit admin DOMAIN ACTION --json`. The input is a single UTF-8 JSON object
of unique string fields, at most 1 MiB. Pass `{}` for actions without fields.
Configure an authenticated HTTPS profile. Plain HTTP is limited to loopback.

| Domain | Operations |
|---|---|
| [credentials](admin-credentials.md) | Domains, metadata, tracked usage, create, rotate, delete |
| [jobs](admin-jobs.md) | Create, copy, move, rename, delete, patch, history, rollback, drift |
| [pipeline](admin-pipeline.md) | Discovery, parameters, triggers, input, SCM changes and recovery |
| [system](admin-system.md) | Health, nodes, executors, queue, roles, plugins, libraries and pending approvals |
| [evidence](admin-evidence.md) | Stage wait, downstream graph and local HTML export |
| [archives](admin-archives.md) | Filtered inventory and local downloads |
| local | Receipt lookup by idempotency key |

## Submission and recovery

1. Supply a unique, nonsecret `--idempotency-key KEY` for a change. An initial
   request returns `state=planned` and `requestHash`. Review the target,
   preconditions and intended input. Plans exclude secret values.
2. After explicit approval, repeat the input with the same key and
   `--apply HASH`. The backend recomputes the keyed digest over the principal,
   controller, request and projected preflight. An altered plan fails with exit 4.
3. Before submitting, the client reserves the key under
   `admin-receipts` in its configuration directory. The journal contains the
   action, digest, state and optional queue ID. A key can be claimed only once
   in that directory. Other machines and other directories have separate journals.
4. Use `jkit admin local receipt --json --idempotency-key KEY` after a lost
   response. Exit 7 or a missing final record requires checking Jenkins state.
   Never retry with a new key to bypass an uncertain submission.

`accepted` and `submitted` acknowledge a request. Only `verified` confirms the
documented readback. Inspect inner fields for partial reads, failed validation,
timeouts and plugin installation failures. A concurrent writer can still change
Jenkins between preflight and submission. Inverse operations need a new plan
and approval. Deletion and secret rotation have no automatic rollback.
Local downloads and HTML exports create files immediately and never submit a
Jenkins change. Keep the destination private.
