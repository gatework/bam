# Migrating from v0.4.2

The module path remains `github.com/gatework/bam`. These changes apply to
v0.5.0. The released v0.4.2 tag retains the earlier signatures.

## Source changes

| Previous call site | Replacement |
| --- | --- |
| `dns.RecordQuery{…}` | Pass a `dns.RecordSelector` to `dns.NewRecordQuery` and check the error. |
| `query.ListOptions` and `records.Search(ctx, query)` | Call `records.Search(ctx, query, opts)` on a zone or global handle. |
| Offset or extra filters on a unique record lookup | Use `Find(ctx, query)` for one match from the beginning of the selection. Use `Search` for paging. |
| `ipam.AddressQuery{…}` | Pass an `ipam.AddressSelector` to `ipam.NewAddressQuery` and check the error before `Search(ctx, query, opts)`. |
| Empty selector | Use `All(ctx, opts)` on the intended parent. An unset query fails before network access. |

```go
q, err := dns.NewRecordQuery(dns.RecordSelector{
    AbsoluteName: "app.example.test", Kind: dns.Host,
})
if err != nil {
    return err
}
for record, err := range dns.New(client).Records(zoneID).Search(ctx, q, bam.ListOptions{Limit: 100}) {
    if err != nil {
        return err
    }
    _ = record
}
addresses, err := ipam.NewAddressQuery(ipam.AddressSelector{
    ConfigurationID: configurationID, State: ipam.StateStatic,
})
if err != nil {
    return err
}
for address, err := range ipam.New(client).GlobalAddresses().Search(ctx, addresses, bam.ListOptions{}) {
    if err != nil {
        return err
    }
    _ = address
}
```

## Operational changes

- Use `LookupNetwork` for a canonical exact prefix within a configuration and
  `ContainingZone` for the most specific ordinary zone in one view. They make
  no changes. The CLI additionally verifies ownership and deployed roles.
- A mixed child page can yield zero matching rows and still have a next page.
  Follow HAL links or use `All`. A projected child query may also return `type`.
- For related calls use `ctx = client.BindSession(ctx)`. A later login or logout
  invalidates the binding. On `bam.ErrSessionChanged`, start a new read under
  the intended identity and reconcile earlier writes.
- Test `errors.As(err, &accepted)` for a variable of type `*bam.AcceptedError`
  before treating a response as malformed. The error can contain both a 202
  receipt and a read or protocol failure. The resource can be nil. Keep locations,
  workflow bodies and appliance diagnostics out of routine logs.
- The standard transport rejects replay keys on mutations. A custom transport
  is responsible for its own retry policy. Never automatically replay a write.
- Call `task.Outcome()` to distinguish pending, terminal success including warnings,
  terminal failure and unrecognized states. `Wait` checks identity across polls.
  Check the first observation against any prior submission receipt as well.
- Network updates check the effective gateway and prefix together. A request
  header alone cannot change the values seen by `NetworkChanges.Apply`.
  Review gateway changes explicitly when resizing an IPv4 network.

## Coordinated rollout

1. Run `make check` in BAM and test the downstream checkouts with
   `sh scripts/check-downstream.sh`. The script uses disposable module files.
2. Pin BAM v0.5.0 in bam-cli. Its
   zone-scoped list uses `All` plus a single optional owner filter. Its operator
   routes keep host writes under human control. Verify the connector tag matches
   the selected SSH dialer API before publishing bam-cli.
3. Pin that bam-cli tag in netops-cli and verify the suite operation catalog.
   Pin the matching netops tag for preflight support. Publish netops-cli only
   after the independent module checks pass.
4. Upgrade bam-cli and netops-cli together in net-mcp, run `go mod tidy`,
   `make GOWORK=off check`, the managed BAM fixture and the BAM route checks.
   Confirm the resolved versions with `GOWORK=off go list -m all`.
5. Roll back binaries as a compatible set. Keep unfinished receipts with their
   originating CLI version. Reconcile actual BAM objects and task IDs before a
   retry. A software rollback does not undo a configuration or deployment.
