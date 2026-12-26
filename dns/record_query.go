package dns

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

// RecordSelector supplies equality predicates for NewRecordQuery. Zero values
// omit individual predicates. Kind is the BAM discriminator, while RecordType
// is the DNS mnemonic used by generic records.
type RecordSelector struct {
	ConfigurationID int64
	Name            string
	AbsoluteName    string
	Kind            RecordKind
	RecordType      string
	LinkedRecordID  int64
}

// RecordQuery is an immutable, validated record selection. Its zero value
// is invalid. Use NewRecordQuery, or All for an unrestricted traversal.
type RecordQuery struct {
	filter bam.Filter
}

// NewRecordQuery requires at least one predicate. All supplied predicates must
// match. Record kind names are open to newer read-only BAM resource kinds.
func NewRecordQuery(q RecordSelector) (RecordQuery, error) {
	if q == (RecordSelector{}) {
		return RecordQuery{}, fmt.Errorf("dns: select at least one record field")
	}
	for _, value := range []string{q.Name, q.AbsoluteName, string(q.Kind), q.RecordType} {
		if value != "" && strings.TrimSpace(value) == "" {
			return RecordQuery{}, fmt.Errorf("dns: record selector cannot be blank")
		}
	}
	var filters []bam.Filter
	if q.ConfigurationID != 0 {
		filters = append(filters, bam.MatchID("configuration.id", q.ConfigurationID))
	}
	if q.Name != "" {
		filters = append(filters, bam.Match("name", q.Name))
	}
	if q.AbsoluteName != "" {
		filters = append(filters, bam.Match("absoluteName", q.AbsoluteName))
	}
	if q.Kind != "" {
		filters = append(filters, bam.Match("type", string(q.Kind)))
	}
	if q.RecordType != "" {
		filters = append(filters, bam.Match("recordType", q.RecordType))
	}
	if q.LinkedRecordID != 0 {
		filters = append(filters, bam.MatchID("linkedRecord.id", q.LinkedRecordID))
	}
	filter := bam.And(filters...)
	if err := filter.Err(); err != nil {
		return RecordQuery{}, fmt.Errorf("dns: invalid record selector: %w", err)
	}
	return RecordQuery{filter: filter}, nil
}

// IsValid reports whether a constructor supplied a valid selection.
func (q RecordQuery) IsValid() bool { return q.filter.String() != "" }

// Search lazily retrieves records matching both query and any additional
// list predicates. An unset query yields one error without making a request.
func (r RecordItems) Search(ctx context.Context, query RecordQuery, options bam.ListOptions) iter.Seq2[Record, error] {
	return searchRecords(ctx, resource.NewList(r.resources), query, options)
}

func searchRecords(ctx context.Context, records resource.List[Record], query RecordQuery, options bam.ListOptions) iter.Seq2[Record, error] {
	if !query.IsValid() {
		return func(yield func(Record, error) bool) {
			yield(Record{}, fmt.Errorf("dns: record query is unset; use NewRecordQuery"))
		}
	}
	options.Where = bam.And(query.filter, options.Where)
	return records.All(ctx, options)
}

// Find requires exactly one matching record across the entire selection.
// Missing and ambiguous matches return bam.ErrNotFound and bam.ErrAmbiguous.
func (r RecordItems) Find(ctx context.Context, query RecordQuery) (Record, error) {
	return resource.One(r.Search(ctx, query, bam.ListOptions{Limit: 2}))
}

// RecordsByIP resolves an IP within one configuration, then follows its record
// associations. It avoids relying on an undocumented nested-address filter.
// A record linked more than once is yielded once. No matching address is an
// empty result, rather than a mutation or a scan of all DNS records. ID is
// included in projected responses so associations can be deduplicated.
func (c *Client) RecordsByIP(ctx context.Context, configurationID int64, address netip.Addr, options bam.ListOptions) iter.Seq2[Record, error] {
	options.Fields = slices.Clone(options.Fields)
	options.OrderBy = slices.Clone(options.OrderBy)
	if len(options.Fields) > 0 && !slices.Contains(options.Fields, "id") {
		options.Fields = append(options.Fields, "id")
	}
	return func(yield func(Record, error) bool) {
		if !address.IsValid() || address.Zone() != "" {
			yield(Record{}, fmt.Errorf("dns: valid unscoped address is required"))
			return
		}
		bound := c.client.BindSession(ctx)
		addresses := bam.NewCollection[addressMatch](c.client, "addresses")
		seen := make(map[int64]struct{})
		query := bam.ListOptions{Where: bam.And(
			bam.MatchID("configuration.id", configurationID),
			bam.Match("address", address.String()),
		)}
		for matched, err := range addresses.All(bound, query) {
			if err != nil {
				yield(Record{}, err)
				return
			}
			if !matched.matches(configurationID, address) {
				yield(Record{}, &bam.ProtocolError{Method: http.MethodGet, Path: "/api/v2/addresses", Detail: "address query returned a contradictory resource"})
				return
			}
			if !c.yieldAddressRecords(bound, matched.ID, options, seen, yield) {
				return
			}
		}
	}
}

func (c *Client) yieldAddressRecords(ctx context.Context, addressID int64, options bam.ListOptions, seen map[int64]struct{}, yield func(Record, error) bool) bool {
	for record, err := range c.RecordsForAddress(addressID).All(ctx, options) {
		if err != nil {
			yield(Record{}, err)
			return false
		}
		if record.ID <= 0 {
			yield(Record{}, fmt.Errorf("dns: record association returned an invalid resource id"))
			return false
		}
		if _, exists := seen[record.ID]; exists {
			continue
		}
		seen[record.ID] = struct{}{}
		if !yield(record, nil) {
			return false
		}
	}
	return true
}

type addressMatch struct {
	ID            int64           `json:"id"`
	Type          string          `json:"type"`
	Address       netip.Addr      `json:"address"`
	Configuration json.RawMessage `json:"configuration"`
}

func (a addressMatch) matches(configurationID int64, address netip.Addr) bool {
	kind := "IPv6Address"
	if address.Is4() {
		kind = "IPv4Address"
	}
	if a.ID <= 0 || a.Type != kind || a.Address != address {
		return false
	}
	var cfg bam.Reference
	return a.Configuration == nil || json.Unmarshal(a.Configuration, &cfg) == nil && cfg.ID == configurationID
}
