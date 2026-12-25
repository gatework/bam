# Validated queries and host operations

Accepted for v0.5.0. This decision extends [ADR 0003](0003-sdk-composition.md).

## Context

IPAM and DNS can refer to the same address across many views. A partial address
list cannot safely supply the replacement body of a host. A deployment may cover
more than the change just made. A pending workflow, a timeout and a rejected
write each require a different operator decision.

## Decision

- Export named selector fields as inputs. Constructors validate those inputs
  and retain a private filter value. Search accepts pagination separately.
  Unique lookup controls its own page size and begins at offset zero.
- Keep domain receivers concrete and method sets explicit. Shared item operations
  validate the wire identity before decoding the caller's projection. Preserve
  complete documents only where the operation needs them, including edits.
- Bind multi-request operations to the client's authentication generation. A
  session change stops later requests without locking user code or network I/O.
  This gives no isolation from concurrent edits on the appliance.
- Require a valid next link whenever a page advertises one. A relationship
  mutation that needs the whole set must finish reading before it can write.
  Scoped collections with mixed types keep the server's cursor and select the
  intended kind locally. List filters and accepted item kinds serve different roles.
- Keep allocation, address linking, host creation, task submission and observation
  independent. The caller selects conflict policy, persistent receipts, deployment
  eligibility and recovery. The SDK has no dependency on CLI storage or commands.

## Consequences

Changing a query literal requires a source migration. See the
[migration guide](../migration-after-v0.4.2.md). Existing zone and network reads
support [an executable host example](../../example_host_test.go). The example
uses a new fixture with a single view. The coordinated CLI handles existing hosts,
state checks, recovery and deployment consent. A successfully verified BAM
configuration and an observed answer from a DNS server are separate evidence.
