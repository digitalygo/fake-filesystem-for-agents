# FFS managed integration V1

Base `/v1/managed/{namespace}/{workspace_id}`, Authorization: Bearer infrastructure-configured service token. Namespace `envai`; workspace IDs accept `wsp_` prefixed ULIDs. Principals are server-configured with namespace, workspace allowlist (or explicit `*` trusted service scope), and capabilities `read`, `artifact_write`, `lifecycle`, `outbox`. No role supplied by a model grants authority. Missing credentials fail closed. Existing legacy namespace behavior remains compatible outside registered managed roots.

All paths below are relative to base. Errors: `{"error":{"code":"revision_conflict","message":"..."}}`; codes `invalid_request` (400), `not_found` (404), `revision_conflict`, `already_exists`, `lease_lost`, `idempotency_conflict` (409), `immutable`, `forbidden_scope` (403), `transient_failure` (503). Auth failure is 401 forbidden_scope.

## Scope

POST `/scope` with `{"root_path":"/workspaces/{workspace_id}/wiki"}` (root_path optional). Root is derived by server; any different value is rejected. Requires lifecycle capability. Response `{namespace,workspace_id,root_path,inventory_revision}`. Registration idempotent and rejects overlapping roots/nonempty legacy content rather than silently importing it.

## Exact documents and inventory

GET `/documents/{handle}?offset=0&limit=1048576` or GET `/documents?path=artifacts/example.md&offset=0&limit=1048576` => `{handle,path,kind,revision,checksum,content,offset,next_offset,is_complete,total_bytes}`. Opaque handle is independent from SQL ID. Revision is positive integer, checksum lowercase SHA-256 hex of exact UTF-8 bytes. kind raw|artifact. Content preserves every byte including trailing newline. Offsets are bytes; offset inside a UTF-8 codepoint is invalid_request. Limit cuts only at a complete codepoint, next_offset is the next readable byte position (null when complete). All metadata returned for full document. Default chunk 1 MiB, maximum 8 MiB. A limit smaller than the next codepoint is invalid_request.

GET `/inventory?kind=artifact&query=literal&limit=100&cursor=...` => `{entries:[{handle,path,kind,revision,checksum,total_bytes}],inventory_revision,examined_count,total_count,is_complete,next_cursor}`. kind optional raw|artifact; query optional case-sensitive literal substring in path or exact content (not regex). total_count is the exact number of matching documents; examined_count is the number of eligible documents inspected for the complete search (not merely page results). Ordered by handle, cursor binds scope/filter/inventory revision. Any mutation invalidates an old cursor with revision_conflict; restart enumeration. Limit default100 max1000, explicit continuation until complete. No silently incomplete search.

## Leases

GET `/leases/resource?resource=...` returns `{resource,fence}` (0 if never granted). Record this observed fence before issuing a new durable lease request.

POST `/leases/acquire`: `{lease_request_id,expected_fence,resource,holder,operation_id,priority,ttl_seconds}`. expected_fence is required, including zero. A previously unseen request is accepted only if its expected_fence equals the locked resource fence; mismatch durably rejects it with lease_lost. Never refresh the expected fence of an old request ID. Known queued request retries keep their original hash and queue position despite later resource-fence changes. priority retrieval|outbox|lifecycle; ttl_seconds default30, range1..300. resource `path:artifacts/a.md` for create, `handle:<opaque>` for update/move/delete. A path resource MUST be currently absent; existing documents always use their handle, checked again at mutation commit. Existing handle remains the contention key across move. Returns `{status:"granted",grant:{lease_request_id,resource,holder,operation_id,fence,expires_at}}` (200) or `{status:"queued",grant:null}` (202). Server DB assigns monotone fence and clock expiry. Requests persist FIFO within priority, outbox/lifecycle before retrieval, without interrupting a valid holder. Request identity is durable; identical retries return current grant or queued state. An expired/released/lost lease_request_id always returns lease_lost, never reacquires. Same lease_request_id with different payload returns idempotency_conflict. A successor uses a new lease_request_id.

Queued requests expire after five minutes without a grant; retries do not extend their queue deadline.

POST `/leases/renew` with `{grant:{...},ttl_seconds:30}` => `{status:"granted",grant:{...}}`. Only current unexpired grant renews; a higher-priority waiter prevents renewal. POST `/leases/release` with `{grant:{...}}` => `{released:true}`. Does not acquire for a waiter automatically; queued request retries acquire. An idle lower-priority grant yields with lease_lost if a higher-priority request has queued before its mutation starts; its grant becomes terminal. A transaction already applying completes before a new waiter can enqueue. Priorities are restricted by server principal capabilities. Fence/holder/request/operation/resource are checked after locking the resource in the mutation transaction using FFS clock_timestamp().

## Mutations and receipts

POST `/mutations`: `{mutation_id,operation,kind,path,handle,expected_revision,content,grant}`. Operations:
- create: kind raw|artifact, path and content; target must not exist. RAW creation only in inbox/. Artifact creation only artifacts/.
- update: handle + expected_revision + content. Artifact only.
- move: handle + expected_revision + path. RAW lifecycle only between inbox/, raw/, outbox/; no outbox-to-active move. Artifact path remains artifacts/.
- delete: handle + expected_revision.

RAW create/move/delete requires lifecycle; update is always immutable. Artifact mutation requires artifact_write (delete also outbox capability). Outbox principal can acquire outbox priority; inbox/lifecycle does not implicitly gain artifact writes. Mutation success is HTTP200 receipt `{mutation_id,status:"applied",handle,path,kind,revision,checksum,deleted}`. Every mutation increments document revision including move and delete. Delete receipt is retained after content deletion; path recreation gets a new handle.

GET `/mutations/{mutation_id}` returns the exact stored receipt or 404 not_found. Receipt and document mutation are committed atomically. Request hash covers semantic payload and scope, excluding grant; same mutation_id and same semantic payload returns original receipt even after lease expiry, provided caller remains authorized. Different semantic payload returns idempotency_conflict. Store no Markdown in journal. Successful receipt replay does not rewrite content. Every successfully committed mutation consumes/releases its grant atomically; explicit release afterward is idempotent, and a replay never releases a different grant. Failed/conflicting mutations leave the lease and queue unchanged. A transient/ambiguous response MUST be resolved via status before regeneration. Not_found does not authorize blind replay with a changed payload. No distributed transaction with Envai catalog/S3 is claimed.

## Legacy safety

Registered managed roots are excluded from every legacy read/list/search/download. Writes, parent recursive deletion/moves/copies, conversion and archive routes cannot mutate or leak managed documents. PostgreSQL mutation guard applies to all vfs_nodes changes, including background conversion/archive jobs, unless the managed repository has established its transaction scope. Managed exact API is the only route; Envai additionally gates RAW lifecycle visibility per current application state.
