# bam

A standard-library-only Go client for BlueCat Address Manager **RESTful v2**.
Requires Go 1.26 or later. There is no SOAP or
REST v1 compatibility layer.

The latest published release is installed with the following command.

```sh
go get github.com/gatework/bam@v0.6.0
```

Version **v0.6.0** moves ID-based operations on
mutable child resources to explicit global selectors. Read the
[migration guide](docs/migration-after-v0.5.0.md) before changing callers.

Version `v0.5.0` changes record and address queries. Review the
[migration from v0.4.2](docs/migration-after-v0.4.2.md) and the
[SDK and operator boundaries](docs/adr/0004-queries-and-host-operations.md).
Run `go test . -run '^Example_host$' -v` for a synthetic allocation, HostRecord
creation and association readback.

Version `v0.4.0` makes handle implementations private and adds immutable option
queries. Existing handle method signatures and HTTP contracts are retained;
direct access to former embedded fields requires the
[v0.4.0 migration](docs/migration-v0.4.0.md). The module path remains
`github.com/gatework/bam`. The earlier
[typed API decision](docs/adr/0002-typed-domain-capabilities.md) covers v0.1 migration.

## Domains

| Package | Responsibility |
| --- | --- |
| `bam` | JSON transport, authentication, errors, pagination, lossless documents and explicit field changes |
| `configuration` | Configuration creation and metadata updates |
| `dns` | Views, zones, typed records, IP associations, searches, DNS options and roles |
| `dns/responsepolicy` | Domain response policies, policy items and local RPZs |
| `dns/accesscontrol` | Ordered client IP/CIDR ACLs and query/recursion access options |
| `ipam` | Blocks, networks, static assignments, administrative reservations, next-address allocation, MAC resources and IP/MAC queries |
| `dhcp` | DHCPv4 ranges, reservations, MAC pool membership, lease observations, options and roles |
| `deployment` | Server/interface discovery, explicit deployment submission and bounded task observation |

The protocol baseline is **BAM 9.6**. Resource contracts come from a preserved
vendor 9.5 OpenAPI export cross-checked with the official 9.6 changes. This is
not a complete 9.6 appliance schema or a live acceptance result. The
[capability matrix](docs/rest-v2-coverage.md) records implemented operations,
schema provenance, version differences and remaining gaps.

## Client and allocation

Create a shared client with `bam.New("https://bam.example")`, then authenticate
using `client.Login(ctx, username, password)`. An existing v2 token can be supplied
with `bam.WithBasicAuth(username, apiToken)`; `bam.WithBearerToken(token)` supports
externally managed OAuth credentials. Credentials are isolated per client.

Requests and session operations on a zero-value client return
`bam.ErrUninitializedClient`. Check it with `errors.Is`. Calling
`CloseIdleConnections` on an uninitialized client is safe.

All network operations take a caller-owned context. Logout changes the remote
session. `CloseIdleConnections` closes this client's private idle connections.
If you supply a transport with `WithHTTPClient`, you own its connection pool. Use a separate,
bounded logout context if the operation's context has already expired.

```go
import (
    "context"
    "net/netip"

    "github.com/gatework/bam"
    "github.com/gatework/bam/ipam"
)

func assignServer(ctx context.Context, client *bam.Client, networkID int64) (ipam.Address, error) {
    return ipam.New(client).Addresses(networkID).AssignStatic(ctx, ipam.AddressSpec{
        Name:    "application",
        Address: netip.MustParseAddr("192.0.2.10"),
    })
}
```

`AssignStatic` creates a `STATIC` allocation. `Reserve` holds an IPv4 address as
`RESERVED` without a DHCP binding. `dhcp.Reservations(networkID).Create` creates
`DHCP_RESERVED` with a MAC. These are different business operations; see the
[executable allocation example](ipam/example_test.go).

`AllocateNext` sends one allocation request and lets BAM choose the address.
`Available` only queries unassigned IPAM candidates; it does not reserve them or
report DHCP lease availability. `LookupIP` and `LookupMAC` require a configuration,
and `AddressesByMAC` traverses the MAC's address association. Exact lookups return
`bam.ErrNotFound` or `bam.ErrAmbiguous` instead of choosing an arbitrary result.

## Reads and updates

Domain handles expose supported operations with typed specifications and changes.
For child resources, use the parent for listing, lookup and creation.
Use global selectors such as `GlobalRecords()` to read, update or delete an
existing resource by ID. Verify membership before writing when it matters.
Relationship operations retain their nested scope. `Unlink` removes a membership.
`Delete` removes a resource.

`Page` reads one page. `All` is a lazy `iter.Seq2`; breaking iteration stops further
requests. Filters compose with `bam.Match`, `MatchID`, `Contains`, `And` and `Or`:

```go
for address, err := range ipam.New(client).Addresses(networkID).All(ctx, bam.ListOptions{
    Where:   bam.Match("state", string(ipam.StateStatic)),
    OrderBy: []string{"id"},
    Limit:   200,
}) {
    if err != nil {
        return err
    }
    // Use address.Address, address.State and address.MACAddress.
}
```

Typed `Update` reads a complete document, applies selected changes and sends PUT.
It retains unmodeled fields and large integers. Both `Update` and low-level
`Replace` reject documents with redacted fields or malformed redaction metadata
before sending PUT. A zero `bam.Field` leaves a value
unchanged; `bam.Set(false)` and `bam.Set(0)` explicitly write zero values.
`bam.Clear[T]()` writes null only where that resource contract permits it.
Deleting a local DNS/DHCP option restores inheritance; an empty option value does
not. Unconditional updates can race with concurrent writers. For an endpoint
that enforces preconditions, use `Collection.DocumentWithETag` and pass the
returned tag to `bam.WithIfMatch` on the write. The SDK never retries mutations.

```go
_, err := dns.New(client).GlobalRecords().Update(ctx, recordID, dns.HostChanges{
    Addresses:     bam.Set([]netip.Addr{netip.MustParseAddr("192.0.2.11")}),
    ReverseRecord: bam.Set(false),
}, bam.WithChangeControlComment("Move application address"))
```

[DNS documentation](dns/README.md) describes record variants, complete host-address
preservation, view-scoped absolute zone lookup and subtype-specific updates.
[DHCP documentation](dhcp/README.md) covers reservation lookup, range discovery,
lease observations and common client options. Both domains support exact local
option lookup with a server scope, including an all-server override.
`bam.Collection` and `Client.Do` remain
explicit low-level extension points; their existence does not establish support
for an unmodeled operation.

## Blacklists and deployment

Response policies match DNS names or responses. Client ACLs match IPs, networks,
named ACLs or TSIG keys and preserve evaluation order. They have separate packages;
see the [blacklist workflows](docs/blacklists.md).

Configuration writes do not submit deployment tasks. Configure roles and options,
then explicitly submit and observe a deployment:

```go
deployments := deployment.New(client)
task, err := deployments.ForServer(serverID).Full(ctx, deployment.DNS)
if err != nil {
    return err
}
task, err = deployments.Tasks().Wait(ctx, task.ID, deployment.WaitOptions{})
```

Submission is not completion. `Wait` distinguishes pending, failure, cancellation,
completion and unknown states, and preserves completion warnings. Cancelling the
wait does not cancel the server task. Existing appliance dynamic-update and instant
deployment settings can still cause writes to take effect immediately; the client
does not silently rewrite those settings.

HTTP 202 retains `*bam.AcceptedError` even when the workflow body cannot be
decoded. Inspect it first and reconcile before any further mutation. Binding a
multi-step operation with `client.BindSession(ctx)` stops follow-up requests after
a session change. A custom transport must never replay a mutation. The SDK blocks
both standard idempotency headers on writes. HTTP failures use `*bam.APIError`; malformed success
responses use `*bam.ProtocolError`. Inspect errors with `errors.Is` / `errors.As`.

## Verification and release

HTTP contract tests exercise public APIs against `httptest`, without BAM
credentials or live mutations:

```sh
go test -race -shuffle=on -timeout 60s ./...
go vet ./...
go build ./...
GOTOOLCHAIN=go1.26.0 GOWORK=off go test -timeout 60s ./...
```

Redirects and cross-origin or scope-changing pagination are rejected. TLS
verification stays enabled. Default request timeout and response limit are
30 seconds and 16 MiB; configure them or inject an `http.Client` as needed.

See the [glossary](GLOSSARY.md), [domain design](docs/adr/0002-typed-domain-capabilities.md)
and [changelog](CHANGELOG.md). Releases use successful same-commit CI artifacts
and verify downloaded assets before publication. Local tests do not establish
live appliance acceptance or publication of a new version.

## Development

Run `make check` to use the published go-standards v1.2.0 lint, formatting, architecture, race and vulnerability gates, plus module verification, build and workflow checks. These development tools are not runtime module dependencies.
