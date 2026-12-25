package dhcp

import (
	"context"
	"encoding/json"
	"fmt"
	"iter"
	"net/http"
	"net/netip"

	"github.com/gatework/bam"
	"github.com/gatework/bam/internal/resource"
	"github.com/gatework/bam/ipam"
)

// ReservationSpec binds an exact IPv4 address to a MAC for DHCP. This is distinct
// from an IPAM administrative reservation, which does not create a DHCP binding.
type ReservationSpec struct {
	Name    string
	Address netip.Addr
	MAC     ipam.MACReference
}

// MarshalJSON validates and encodes the RESTful v2 JSON representation.
func (s ReservationSpec) MarshalJSON() ([]byte, error) {
	if !s.Address.Is4() {
		return nil, fmt.Errorf("dhcp: reservation requires an ipv4 address")
	}
	return json.Marshal(ipam.AddressSpec{Name: s.Name, Address: s.Address, State: ipam.StateDHCPReserved, MACAddress: &s.MAC})
}

// ReservationChanges updates a reservation's name or MAC while retaining its
// address and DHCP_RESERVED state. Reassign an address through IPAM explicitly.
type ReservationChanges struct {
	Name bam.Field[string]
	MAC  bam.Field[ipam.MACReference]
}

// Apply validates and applies explicitly set fields to the complete resource document.
func (c ReservationChanges) Apply(d bam.Document) error {
	if _, err := decodeReservation(d); err != nil {
		return err
	}
	return c.apply(d)
}

func (c ReservationChanges) apply(d bam.Document) error {
	if c.MAC.IsNull() {
		return fmt.Errorf("dhcp: reservation cannot clear its mac binding")
	}
	return (ipam.AddressChanges{Name: c.Name, MACAddress: c.MAC}).Apply(d)
}

// Reservations manages DHCPv4 bindings in a network. Global resource IDs are
// checked for DHCP_RESERVED before reads, updates, or deletion.
type Reservations struct {
	resources resource.List[ipam.Address]
}

// Create creates one typed resource without retrying the mutation.
func (r Reservations) Create(ctx context.Context, spec ReservationSpec, options ...bam.WriteOption) (ipam.Address, error) {
	result, err := resource.CollectionOf(r.resources).Create(ctx, spec, options...)
	if err != nil {
		return ipam.Address{}, err
	}
	return confirmReservation(http.MethodPost, result, spec.Address, spec.MAC)
}

// Get reads and validates the resource with the supplied ID.
func (r Reservations) Get(ctx context.Context, id int64) (ipam.Address, error) {
	document, err := resource.CollectionOf(r.resources).Document(ctx, id)
	if err != nil {
		return ipam.Address{}, err
	}
	return decodeReservation(document)
}

// Update reads the complete resource and applies typed changes without retrying the mutation.
func (r Reservations) Update(ctx context.Context, id int64, changes ReservationChanges, options ...bam.WriteOption) (ipam.Address, error) {
	var before ipam.Address
	result, err := resource.CollectionOf(r.resources).Update(ctx, id, func(d bam.Document) error {
		current, err := decodeReservation(d)
		if err != nil {
			return err
		}
		before = current
		return changes.apply(d)
	}, options...)
	if err != nil {
		return ipam.Address{}, err
	}
	expected, changed := changes.MAC.Value()
	if !changed && before.MACAddress != nil {
		expected.ID, expected.Address = before.MACAddress.ID, before.MACAddress.Address
	}
	return confirmReservation(http.MethodPut, result, before.Address, expected)
}

// Delete deletes the resource without retrying the mutation.
func (r Reservations) Delete(ctx context.Context, id int64, options ...bam.WriteOption) error {
	addresses := resource.CollectionOf(r.resources)
	ctx = addresses.BindSession(ctx)
	if _, err := r.Get(ctx, id); err != nil {
		return err
	}
	return addresses.Delete(ctx, id, options...)
}

// AllocateNext creates a binding using one server-side allocation request.
func (r Reservations) AllocateNext(ctx context.Context, name string, mac ipam.MACReference, options ...bam.WriteOption) (ipam.Address, error) {
	spec := ipam.NextAddressSpec{Name: name, State: ipam.StateDHCPReserved, MACAddress: &mac}
	result, err := resource.CollectionOf(r.resources).Create(ctx, spec, options...)
	if err != nil {
		return ipam.Address{}, err
	}
	return confirmReservation(http.MethodPost, result, netip.Addr{}, mac)
}

// Page fetches one page within the selected collection scope.
func (r Reservations) Page(ctx context.Context, options bam.ListOptions) (bam.Page[ipam.Address], error) {
	return r.resources.Page(ctx, options)
}

// All follows bounded pagination while the caller continues iteration.
func (r Reservations) All(ctx context.Context, options bam.ListOptions) iter.Seq2[ipam.Address, error] {
	return r.resources.All(ctx, options)
}

func decodeReservation(d bam.Document) (ipam.Address, error) {
	var address ipam.Address
	if err := d.Decode(&address); err != nil {
		return ipam.Address{}, &bam.ProtocolError{Method: http.MethodGet, Detail: "decode DHCP reservation", Err: err}
	}
	if !isReservation(address) || !address.Address.Is4() {
		return ipam.Address{}, fmt.Errorf("dhcp: operation requires a dhcpv4 reservation")
	}
	return address, nil
}

// Compare MAC identifiers only when the request and reply share the same
// representation. A MAC reference by ID may be expanded or omitted by BAM.
func confirmReservation(
	method string,
	result ipam.Address,
	requested netip.Addr,
	mac ipam.MACReference,
) (ipam.Address, error) {
	if !isReservation(result) || !result.Address.Is4() {
		return ipam.Address{}, &bam.ProtocolError{Method: method, Detail: "response is not a DHCPv4 reservation"}
	}
	if requested.IsValid() && requested != result.Address {
		return ipam.Address{}, &bam.ProtocolError{Method: method, Detail: "reservation address differs from request"}
	}
	if actual := result.MACAddress; actual != nil {
		wrongID := mac.ID > 0 && actual.ID != 0 && actual.ID != mac.ID
		wrongAddress := mac.Address.IsValid() && actual.Address.IsValid() && actual.Address != mac.Address
		wrongType := actual.Type != "" && actual.Type != "MACAddress"
		if wrongID || wrongAddress || wrongType {
			return ipam.Address{}, &bam.ProtocolError{Method: method, Detail: "reservation MAC differs from request"}
		}
	}
	return result, nil
}
