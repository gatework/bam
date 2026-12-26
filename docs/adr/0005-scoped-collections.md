# Mutable collection scopes and conditional writes

Status: accepted in v0.6.0. Refines ADR 0003
and ADR 0004.

## Decision

BAM assigns global resource IDs. For most child collections, supplying the
parent changes the URI for a list or creation only. A type offering
`Records(zoneID).Delete(ctx, recordID)` conceals that deletion ignores the
zone. Require a global selector for ID-based operations on the 18 mutable
child handle types in the [migration table](../migration-after-v0.5.0.md).

The internal scoped collection composes a list and a typed creation method.
It has no accessors for extracting an unrestricted collection. Existing-item
operations have a separate internal handle. Specialized read/edit/write paths
use private fields and explicit public methods. Links use one nested collection
for each relationship, including removal. Global ID operations cannot prove
membership, so applications doing scoped changes must still verify ownership.

The protocol layer can return a strong ETag alongside the complete document
from the same response. A write option carries that exact tag in If-Match.
Runtime state, transport wrappers and shared response slots are unnecessary
for version tracking. Endpoint support and review policy belong to the caller.
The existing authentication generation binding, response bounds, document
validation and single-attempt write rules still apply.

## Verification

`TestPublicAPI_Scopes` checks method availability on parent and global handles.
`TestPublicAPI_Encapsulation` checks that public handles keep implementation
fields private. HTTP tests cover nested membership, global item paths, unknown
JSON fields, invalid tags and rejection of stale writes.
