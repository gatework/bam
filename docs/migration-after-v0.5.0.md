# Migrating from v0.5.0

In v0.6.0, a parent handle for a mutable child
resource lists, finds and creates within its selected parent. Earlier versions
also accepted IDs on those handles and addressed the corresponding **global**
resource. That path discarded the parent ID, which could make an update look
more narrowly scoped than it was.

Use the parent to identify the resource, verify its ownership where required,
then use the corresponding global selector to operate by ID.

| Package | Parent selector | Global selector |
| --- | --- | --- |
| `dns` | `Views` | `GlobalViews` |
| `dns` | `Zones`, `Subzones` | `GlobalZones` |
| `dns` | `Records` | `GlobalRecords` |
| `dns` | Scoped options such as `ZoneOptions` | `GlobalOptions` |
| `dns` | Scoped roles such as `ZoneRoles` | `GlobalRoles` |
| `dns/accesscontrol` | `Lists` | `GlobalLists` |
| `dns/responsepolicy` | `Policies` | `GlobalPolicies` |
| `dns/responsepolicy` | `Items` | `GlobalItems` |
| `dns/responsepolicy` | `Zones` | `GlobalZones` |
| `ipam` | `Blocks`, `Subblocks` | `GlobalBlocks` |
| `ipam` | `Networks` | `GlobalNetworks` |
| `ipam` | `Addresses` | `GlobalAddresses` |
| `ipam` | `MACAddresses` | `GlobalMACAddresses` |
| `dhcp` | `Reservations` | `GlobalReservations` |
| `dhcp` | `Ranges` | `GlobalRanges` |
| `dhcp` | `MACPools` | `GlobalMACPools` |
| `dhcp` | Scoped options such as `NetworkOptions` | `GlobalOptions` |
| `dhcp` | Scoped roles such as `NetworkRoles` | `GlobalRoles` |

Move `Get`, `Document`, `Update` and `Delete` calls to the right column.
The new `dhcp.ReservationItems` supports `Get`, `Update` and `Delete`, retaining
the IPv4 and DHCP_RESERVED checks. Use `GlobalAddresses().Release` to release
an IP allocation and `GlobalOptions().RestoreInheritance` for local overrides.

```go
clientDNS := dns.New(client)
query, err := dns.NewRecordQuery(dns.RecordSelector{Name: "app", Kind: dns.Host})
if err != nil {
    return err
}
host, err := clientDNS.Records(zoneID).Find(ctx, query)
if err != nil {
    return err
}
_, err = clientDNS.GlobalRecords().Update(ctx, host.ID, dns.MetadataChanges{
    TTL: bam.Set[int64](300),
})
return err
```

Relationship operations such as `RecordsForAddress(id).Unlink` and
`MACMembers(id).Unlink` still address nested paths. They remove only the link.
The configuration root, deployment discovery, task observation, `Client.Do`
and low-level `Collection` keep their previous scope rules. Low-level
`ChildCollection` still uses global item paths.

## Conditional writes

When the endpoint is known to enforce conditional requests, fetch the complete
document and its tag together. Supply that exact tag for the subsequent write.

```go
ctx = client.BindSession(ctx)
zones := bam.NewCollection[dns.Zone](client, "zones").WithItemTypes("Zone")
doc, tag, err := zones.DocumentWithETag(ctx, zoneID)
if err != nil {
    return err
}
if err := doc.Set("deploymentEnabled", false); err != nil {
    return err
}
_, err = zones.Replace(ctx, zoneID, doc, bam.WithIfMatch(tag))
return err
```

`DocumentWithETag` requires a single strong quoted tag of at most 256 bytes,
with visible ASCII inside the quotes. `IsStrongETag` checks this format for
stored tags. A missing, weak, malformed or repeated response tag fails the
versioned read. Ordinary `Document` still works without a tag. A failed
precondition remains an `*bam.APIError` with HTTP status 412. Re-read and review
the current object before deciding on another write. The SDK does not retry.

## Other behavior changes

- HTTP 206 and successful responses containing invalid UTF-8 now produce
  `*bam.ProtocolError`. A partial response cannot establish the outcome of a
  write. Verify the resource before deciding how to proceed.
- `All` accepts HAL cursor links and changes in page size. When links provide
  an offset it must advance, and any limit must be positive. Repeated numeric
  parameters or malformed values stop iteration with `*bam.ProtocolError`.
- Exact prefix and range lookups return `*bam.ProtocolError` when a unique
  result contradicts the requested resource. An IPv4 block can contain either
  a CIDR or the equivalent inclusive interval.
- Default clients clone the standard HTTP transport. When you pass a transport
  via `WithHTTPClient`, close idle connections on that transport yourself.
