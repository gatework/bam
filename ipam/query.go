package ipam

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/netip"
	"slices"
	"strings"

	"github.com/gatework/bam"
	"github.com/gatework/bam/internal/resource"
)

// AddressSelector describes allocation predicates. Omitted fields add no
// restriction. ConfigurationID disambiguates overlapping address spaces.
type AddressSelector struct {
	ConfigurationID int64
	Address         netip.Addr
	Name            string
	State           State
}

// AddressQuery is an immutable allocation query. Its zero value is invalid.
// Use NewAddressQuery, or use All to list without a selector.
type AddressQuery struct {
	filter bam.Filter
}

// NewAddressQuery validates at least one selector and snapshots the predicate.
func NewAddressQuery(selector AddressSelector) (AddressQuery, error) {
	var predicates []bam.Filter
	if selector.ConfigurationID != 0 {
		predicates = append(predicates, bam.MatchID("configuration.id", selector.ConfigurationID))
	}
	if selector.Address.IsValid() {
		if _, err := addressFamily(selector.Address); err != nil {
			return AddressQuery{}, err
		}
		predicates = append(predicates, bam.Match("address", selector.Address.String()))
	}
	if selector.Name != "" {
		predicates = append(predicates, bam.Match("name", selector.Name))
	}
	if selector.State != "" {
		predicates = append(predicates, bam.Match("state", string(selector.State)))
	}
	if len(predicates) == 0 {
		return AddressQuery{}, fmt.Errorf("ipam: address query requires at least one selector")
	}
	filter := bam.And(predicates...)
	if err := filter.Err(); err != nil {
		return AddressQuery{}, err
	}
	return AddressQuery{filter: filter}, nil
}

// IsValid reports whether NewAddressQuery supplied a valid predicate.
func (q AddressQuery) IsValid() bool { return q.filter.String() != "" }

// Filter returns the validated BAM allocation predicate.
func (q AddressQuery) Filter() (bam.Filter, error) {
	if !q.IsValid() {
		return bam.Filter{}, fmt.Errorf("ipam: address query is unset; use NewAddressQuery")
	}
	return q.filter, nil
}

// Search lazily retrieves resources matching the typed query.
func (a Addresses) Search(ctx context.Context, query AddressQuery, options bam.ListOptions) iter.Seq2[Address, error] {
	return searchAddresses(ctx, a.resources.List, query, options)
}

// Search lazily retrieves resources matching the typed query.
func (a AddressItems) Search(ctx context.Context, query AddressQuery, options bam.ListOptions) iter.Seq2[Address, error] {
	return searchAddresses(ctx, a.resources.List, query, options)
}

func searchAddresses(
	ctx context.Context,
	collection resource.List[Address],
	query AddressQuery,
	options bam.ListOptions,
) iter.Seq2[Address, error] {
	filter, err := query.Filter()
	if err != nil {
		return func(yield func(Address, error) bool) {
			yield(Address{}, err)
		}
	}
	options.Where = bam.And(options.Where, filter)
	return collection.All(ctx, options)
}

// FindByIP returns exactly one matching allocation in this network.
func (a Addresses) FindByIP(ctx context.Context, address netip.Addr) (Address, error) {
	family, err := addressFamily(address)
	if err != nil {
		return Address{}, err
	}
	options := bam.ListOptions{Where: bam.Match("address", address.String()), Limit: 2}
	result, err := resource.One(a.All(ctx, options))
	if err != nil {
		return Address{}, err
	}
	return checkIP(result, address, family)
}

// LookupIP scopes an exact address lookup to one configuration. It never picks
// an arbitrary first result when overlapping address spaces produce ambiguity.
func (c *Client) LookupIP(ctx context.Context, configurationID int64, address netip.Addr) (Address, error) {
	family, err := addressFamily(address)
	if err != nil {
		return Address{}, err
	}
	where := bam.And(bam.MatchID("configuration.id", configurationID), bam.Match("address", address.String()))
	rows := bam.NewCollection[bam.Document](c.client, "addresses")
	result, err := oneInConfiguration[Address](ctx, rows, configurationID, where)
	if err != nil {
		return Address{}, err
	}
	return checkIP(result, address, family)
}

// FindByAddress requires exactly one resource with the supplied address.
func (m MACAddresses) FindByAddress(ctx context.Context, address MAC) (MACAddress, error) {
	if !address.IsValid() {
		return MACAddress{}, fmt.Errorf("ipam: mac address is required")
	}
	options := bam.ListOptions{Where: bam.Match("address", address.String()), Limit: 2}
	result, err := resource.One(m.All(ctx, options))
	if err != nil {
		return MACAddress{}, err
	}
	return checkMAC(result, address)
}

// LookupMAC requires exactly one MAC resource with the address in the configuration.
func (c *Client) LookupMAC(ctx context.Context, configurationID int64, address MAC) (MACAddress, error) {
	if !address.IsValid() {
		return MACAddress{}, fmt.Errorf("ipam: mac address is required")
	}
	rows := bam.ChildCollection[bam.Document](c.client, "configurations", configurationID, "macAddresses")
	result, err := oneInConfiguration[MACAddress](ctx, rows, configurationID, bam.Match("address", address.String()))
	if err != nil {
		return MACAddress{}, err
	}
	return checkMAC(result, address)
}

// LookupNetwork finds one exact CIDR in a configuration. The prefix must be
// canonical. Missing and duplicate matches return ErrNotFound and ErrAmbiguous.
func (c *Client) LookupNetwork(ctx context.Context, configurationID int64, prefix netip.Prefix) (Network, error) {
	family, err := prefixFamily(prefix)
	if err != nil {
		return Network{}, err
	}
	kind := family + "Network"
	where := bam.And(
		bam.MatchID("configuration.id", configurationID),
		bam.Match("range", prefix.String()),
		bam.Match("type", kind),
	)
	rows := bam.NewCollection[bam.Document](c.client, "networks")
	network, err := oneInConfiguration[Network](ctx, rows, configurationID, where)
	if err != nil {
		return Network{}, err
	}
	return checkNetwork(network, prefix, kind)
}

// AddressesByMAC resolves a hardware address in a configuration, then traverses
// its address association. Results include the current IP state and lease data.
func (c *Client) AddressesByMAC(ctx context.Context, configurationID int64, address MAC, options bam.ListOptions) iter.Seq2[Address, error] {
	options.Fields = slices.Clone(options.Fields)
	options.OrderBy = slices.Clone(options.OrderBy)
	return func(yield func(Address, error) bool) {
		bound := c.client.BindSession(ctx)
		mac, err := c.LookupMAC(bound, configurationID, address)
		if err != nil {
			yield(Address{}, err)
			return
		}
		for address, err := range c.AddressesForMAC(mac.ID).All(bound, options) {
			if !yield(address, err) {
				return
			}
		}
	}
}

// FindByPrefix requires exactly one resource with the supplied canonical prefix.
func (n Networks) FindByPrefix(ctx context.Context, prefix netip.Prefix) (Network, error) {
	family, err := prefixFamily(prefix)
	if err != nil {
		return Network{}, err
	}
	network, err := resource.One(n.All(ctx, bam.ListOptions{Where: bam.Match("range", prefix.String()), Limit: 2}))
	if err != nil {
		return Network{}, err
	}
	return checkNetwork(network, prefix, family+"Network")
}

func checkNetwork(network Network, prefix netip.Prefix, kind string) (Network, error) {
	got, err := netip.ParsePrefix(network.Range)
	if err != nil || network.ID <= 0 || network.Type != kind || got != prefix {
		return Network{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "network does not match requested prefix"}
	}
	return network, nil
}

// FindByPrefix requires exactly one resource with the supplied canonical prefix.
func (b Blocks) FindByPrefix(ctx context.Context, prefix netip.Prefix) (Block, error) {
	family, err := prefixFamily(prefix)
	if err != nil {
		return Block{}, err
	}
	block, err := resource.One(b.All(ctx, bam.ListOptions{Where: bam.Match("range", prefix.String()), Limit: 2}))
	if err != nil {
		return Block{}, err
	}
	if block.ID <= 0 || block.Type != family+"Block" || !matchesBlockPrefix(block.Range, prefix) {
		return Block{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "block does not match requested prefix"}
	}
	return block, nil
}

// IPv4 blocks may be represented by their inclusive address interval.
func matchesBlockPrefix(raw string, prefix netip.Prefix) bool {
	if got, err := netip.ParsePrefix(raw); err == nil {
		return got == prefix
	}
	start, end, ok := strings.Cut(raw, "-")
	if !ok || !prefix.Addr().Is4() || strings.TrimSpace(start) != prefix.Addr().String() {
		return false
	}
	last, err := netip.ParseAddr(strings.TrimSpace(end))
	return err == nil && prefix.Contains(last) && !prefix.Contains(last.Next())
}

// NetworksContaining returns every containing network in the configuration;
// overlapping or nested results remain explicit to the caller.
func (c *Client) NetworksContaining(ctx context.Context, configurationID int64, address netip.Addr, options bam.ListOptions) iter.Seq2[Network, error] {
	options.Where = bam.And(options.Where, bam.MatchID("configuration.id", configurationID), bam.Contains("range", address.String()))
	networks := c.GlobalNetworks().All(ctx, options)
	return func(yield func(Network, error) bool) {
		if configurationID <= 0 {
			yield(Network{}, fmt.Errorf("ipam: configuration id must be positive"))
			return
		}
		if _, err := addressFamily(address); err != nil {
			yield(Network{}, err)
			return
		}
		for network, err := range networks {
			if !yield(network, err) {
				return
			}
		}
	}
}

// Available lists UNASSIGNED candidates from the network's assigned and
// unassigned address collection. It does not list DHCP_FREE pool addresses or
// reserve candidates. AllocateNext selects and allocates in one server mutation.
func (a Addresses) Available(ctx context.Context, options bam.ListOptions) iter.Seq2[Address, error] {
	options.Where = bam.And(options.Where, bam.Match("state", string(StateUnassigned)))
	return a.All(ctx, options)
}

// Check the unique row before exposing it. Some BAM projections omit
// configuration entirely. A present reference must agree with the scope.
func oneInConfiguration[T any](
	ctx context.Context,
	rows bam.Collection[bam.Document],
	configurationID int64,
	where bam.Filter,
) (T, error) {
	var zero T
	if configurationID <= 0 {
		return zero, fmt.Errorf("ipam: configuration id must be positive")
	}
	row, err := resource.One(rows.All(ctx, bam.ListOptions{Where: where, Limit: 2}))
	if err != nil {
		return zero, err
	}
	if raw, found := row["configuration"]; found {
		var ref bam.Reference
		if err := json.Unmarshal(raw, &ref); err != nil || ref.ID != configurationID {
			return zero, &bam.ProtocolError{Method: http.MethodGet, Detail: "lookup returned a different configuration", Err: err}
		}
	}
	var result T
	if err := row.Decode(&result); err != nil {
		return zero, &bam.ProtocolError{Method: http.MethodGet, Detail: "decode lookup result", Err: err}
	}
	return result, nil
}

func checkIP(result Address, address netip.Addr, family string) (Address, error) {
	if result.ID <= 0 || result.Type != family+"Address" || result.Address != address {
		return Address{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "allocation does not match requested address"}
	}
	return result, nil
}

func checkMAC(result MACAddress, address MAC) (MACAddress, error) {
	if result.ID <= 0 || result.Type != "MACAddress" || result.Address != address {
		return MACAddress{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "resource does not match requested mac address"}
	}
	return result, nil
}
