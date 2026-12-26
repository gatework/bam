package dhcp_test

import (
	"errors"
	"io"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/ipam"
)

func TestRanges_FindByRangeAndContaining(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		filter := r.URL.Query().Get("filter")
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/networks/7/ranges" || strings.Contains(filter, "type:") {
			t.Errorf("wrong range scope %s %s", r.Method, r.URL)
		}
		if !strings.Contains(filter, `range:eq("192.0.2.10-192.0.2.50")`) && !strings.Contains(filter, `range:contains("192.0.2.20")`) {
			t.Errorf("wrong range predicate %s", filter)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":1,"data":[{"id":10,"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.50","exclusionRanges":["192.0.2.20-192.0.2.20"],"usage":{"DHCP_LEASED":7}}]}`)
	})
	ranges := client.Ranges(7)
	span := ipam.AddressRange{Start: netip.MustParseAddr("192.0.2.10"), End: netip.MustParseAddr("192.0.2.50")}
	item, err := ranges.FindByRange(t.Context(), span)
	if err != nil || item.ID != 10 || item.Usage["DHCP_LEASED"] != 7 {
		t.Fatalf("range=%+v error=%v", item, err)
	}
	found := false
	for containing, err := range ranges.Containing(t.Context(), netip.MustParseAddr("192.0.2.20"), bam.ListOptions{}) {
		if err != nil {
			t.Fatal(err)
		}
		if containing.ID != 10 || len(containing.ExclusionRanges) != 1 {
			t.Fatalf("containment lost exclusions: %+v", containing)
		}
		found = true
	}
	if !found {
		t.Fatal("range containment did not exercise a result")
	}
}

func TestRanges_FindByRange_UnsetRange(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid range lookup made a request") })
	if _, err := client.Ranges(7).FindByRange(t.Context(), ipam.AddressRange{}); err == nil {
		t.Fatal("accepted unset range")
	}
}

func TestRanges_Containing_InvalidInput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		address netip.Addr
	}{
		{"unset address", netip.Addr{}},
		{"ipv6 address", netip.MustParseAddr("2001:db8::1")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid range lookup made a request") })
			errorsSeen := 0
			for _, err := range client.Ranges(7).Containing(t.Context(), tt.address, bam.ListOptions{}) {
				if err == nil {
					t.Fatal("invalid containment did not return an error")
				}
				errorsSeen++
			}
			if errorsSeen != 1 {
				t.Fatalf("errors=%d", errorsSeen)
			}
		})
	}
}

func TestRanges_FilterMixedChildPages(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		if r.URL.Path != "/api/v2/networks/7/ranges" || r.Method != http.MethodGet {
			t.Error("range query left selected network")
		}
		if query.Get("fields") != "id,type" || strings.Contains(query.Get("filter"), "type:") || !strings.Contains(query.Get("filter"), `name:eq("clients")`) {
			t.Errorf("unexpected projection or filter: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		if query.Get("offset") == "0" {
			_, _ = io.WriteString(w, `{"count":1,"data":[{"type":"IPv6DHCPRange","id":8}],"_links":{"next":{"href":"?offset=1"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"count":2,"data":[{"type":"IPv4DHCPRange","id":9},{"type":"IPv6DHCPRange","id":10}]}`)
	})
	ranges := client.Ranges(7)
	fields := []string{"id", "untouched"}
	options := bam.ListOptions{Fields: fields[:1], Where: bam.Match("name", "clients")}
	first, err := ranges.Page(t.Context(), options)
	if err != nil || first.Count != 0 || len(first.Data) != 0 || first.Links["next"].Href != "?offset=1" {
		t.Fatalf("first count = %d, next = %s, error = %v", first.Count, first.Links["next"].Href, err)
	}
	next := options
	next.Offset = 1
	second, err := ranges.Page(t.Context(), next)
	if err != nil || second.Count != 1 || len(second.Data) != 1 || second.Data[0].ID != 9 {
		t.Fatalf("second count = %d, error = %v", second.Count, err)
	}
	seq := ranges.All(t.Context(), options)
	if fields[1] != "untouched" {
		t.Fatal("updated caller's projection")
	}
	fields[0] = "name"
	var count int
	for item, err := range seq {
		if err != nil || item.ID != 9 {
			t.Fatalf("range = %d, error = %v", item.ID, err)
		}
		count++
	}
	if count != 1 {
		t.Fatalf("range count = %d", count)
	}
}

func TestRanges_RejectUntypedChildren(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":1,"data":[{"id":12}]}`)
	})
	_, err := client.Ranges(7).Page(t.Context(), bam.ListOptions{})
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
		t.Fatalf("missing range type returned %v", err)
	}
}

func TestRanges_FindByRange_RejectsContradiction(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]string{
		"wrong endpoints":   `{"id":7,"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.49"}`,
		"missing endpoints": `{"id":7,"type":"IPv4DHCPRange"}`,
		"missing id":        `{"type":"IPv4DHCPRange","range":"192.0.2.10-192.0.2.50"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"count":1,"data":[`+row+`]}`)
			})
			span := ipam.AddressRange{Start: netip.MustParseAddr("192.0.2.10"), End: netip.MustParseAddr("192.0.2.50")}
			got, err := client.Ranges(9).FindByRange(t.Context(), span)
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || got.ID != 0 {
				t.Fatalf("id=%d, err=%v", got.ID, err)
			}
		})
	}
}
