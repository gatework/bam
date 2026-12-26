package ipam_test

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/ipam"
)

func TestQueryIteratorsSnapshotOptionsAndSupportConcurrentReuse(t *testing.T) {
	t.Parallel()
	mac, err := ipam.ParseMAC("aa:bb:cc:00:11:22")
	if err != nil {
		t.Fatal(err)
	}
	query, err := ipam.NewAddressQuery(ipam.AddressSelector{ConfigurationID: 7, State: ipam.StateStatic})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	for _, tt := range []struct {
		name, path string
		iterator   func(*ipam.Client, bam.ListOptions) func() error
	}{
		{"address search", "/api/v2/addresses", func(c *ipam.Client, options bam.ListOptions) func() error {
			return consume(c.GlobalAddresses().Search(ctx, query, options))
		}},
		{"containing networks", "/api/v2/networks", func(c *ipam.Client, options bam.ListOptions) func() error {
			return consume(c.NetworksContaining(ctx, 7, netip.MustParseAddr("192.0.2.8"), options))
		}},
		{"MAC associations", "/api/v2/macAddresses/19/addresses", func(c *ipam.Client, options bam.ListOptions) func() error {
			return consume(c.AddressesByMAC(ctx, 7, mac, options))
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			var queryMu sync.Mutex
			var firstQuery string
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.URL.Path == "/api/v2/configurations/7/macAddresses" {
					_, _ = fmt.Fprint(w, `{"count":1,"data":[{"id":19,"type":"MACAddress","address":"aa:bb:cc:00:11:22"}]}`)
					return
				}
				if r.URL.Path != tt.path {
					t.Errorf("path=%s, want %s", r.URL.Path, tt.path)
				}
				query := r.URL.Query()
				if query.Get("fields") != "id,name" || query.Get("orderBy") != "id" {
					t.Errorf("iterator retained caller's mutable slices: %s", r.URL.RawQuery)
				}
				queryMu.Lock()
				if firstQuery == "" {
					firstQuery = query.Encode()
				} else if query.Encode() != firstQuery {
					t.Errorf("reusing iterator changed query: %s; original %s", query.Encode(), firstQuery)
				}
				queryMu.Unlock()
				calls.Add(1)
				_, _ = fmt.Fprint(w, `{"count":0,"data":[]}`)
			})
			fields, order := []string{"id", "name"}, []string{"id"}
			run := tt.iterator(client, bam.ListOptions{Where: bam.Match("name", "workstation"), Fields: fields, OrderBy: order})
			fields[0], order[0] = "configuration", "name"
			for range 2 {
				if err := run(); err != nil {
					t.Fatal(err)
				}
			}
			const workers = 8
			errors := make(chan error, workers)
			start := make(chan struct{})
			var workersDone sync.WaitGroup
			workersDone.Add(workers)
			for range workers {
				go func() {
					defer workersDone.Done()
					<-start
					errors <- run()
				}()
			}
			close(start)
			workersDone.Wait()
			close(errors)
			for err := range errors {
				if err != nil {
					t.Error(err)
				}
			}
			if calls.Load() != workers+2 {
				t.Fatalf("queries=%d, want %d", calls.Load(), workers+2)
			}
		})
	}
}

func consume[T any](sequence iter.Seq2[T, error]) func() error {
	return func() error {
		for _, err := range sequence {
			if err != nil {
				return err
			}
		}
		return nil
	}
}

func TestExactLookups_RejectInvalidResults(t *testing.T) {
	t.Parallel()
	ip := netip.MustParseAddr("192.0.2.8")
	mac, err := ipam.ParseMAC("aa:bb:cc:00:11:22")
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, lookup, row string
	}{
		{"IP wrong value", "IP", `{"id":12,"type":"IPv4Address","address":"192.0.2.7"}`},
		{"IP wrong type", "IP", `{"id":12,"type":"IPv6Address","address":"192.0.2.8"}`},
		{"IP wrong configuration", "IP", `{"id":12,"type":"IPv4Address","address":"192.0.2.8","configuration":{"id":8}}`},
		{"IP empty configuration", "IP", `{"id":12,"type":"IPv4Address","address":"192.0.2.8","configuration":{}}`},
		{"network IP missing ID", "network", `{"type":"IPv4Address","address":"192.0.2.8"}`},
		{"network IP wrong value", "network", `{"id":12,"type":"IPv4Address","address":"192.0.2.9"}`},
		{"MAC wrong value", "MAC", `{"id":12,"type":"MACAddress","address":"aa:bb:cc:00:11:33"}`},
		{"MAC wrong type", "MAC", `{"id":12,"type":"Client","address":"aa:bb:cc:00:11:22"}`},
		{"MAC wrong configuration", "MAC", `{"id":12,"type":"MACAddress","address":"aa:bb:cc:00:11:22","configuration":{"id":9}}`},
		{"MAC null configuration", "MAC", `{"id":12,"type":"MACAddress","address":"aa:bb:cc:00:11:22","configuration":null}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"count":1,"data":[%s]}`, tt.row)
			})
			var id int64
			var err error
			switch tt.lookup {
			case "IP":
				var addr ipam.Address
				addr, err = client.LookupIP(t.Context(), 7, ip)
				id = addr.ID
			case "network":
				var addr ipam.Address
				addr, err = client.Addresses(42).FindByIP(t.Context(), ip)
				id = addr.ID
			case "MAC":
				var link ipam.MACAddress
				link, err = client.LookupMAC(t.Context(), 7, mac)
				id = link.ID
			}
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || id != 0 {
				t.Fatalf("id = %d, error = %v, want an empty result and protocol error", id, err)
			}
		})
	}
}

func TestNewAddressQuery(t *testing.T) {
	t.Parallel()
	selector := ipam.AddressSelector{
		ConfigurationID: 7, Address: netip.MustParseAddr("2001:db8::8"),
		Name: "router", State: ipam.StateStatic,
	}
	query, err := ipam.NewAddressQuery(selector)
	if err != nil || !query.IsValid() {
		t.Fatalf("constructing query: %v", err)
	}
	selector.Name = "changed"
	filter, err := query.Filter()
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range []string{`configuration.id:eq(7)`, `address:eq("2001:db8::8")`, `name:eq("router")`, `state:eq("STATIC")`} {
		if !strings.Contains(filter.String(), part) {
			t.Errorf("missing selector %s", part)
		}
	}
	for _, tt := range []struct {
		name     string
		selector ipam.AddressSelector
	}{
		{"empty", ipam.AddressSelector{}},
		{"negative scope", ipam.AddressSelector{ConfigurationID: -1}},
		{"address zone", ipam.AddressSelector{Address: netip.MustParseAddr("fe80::1%en0")}},
		{"malformed name", ipam.AddressSelector{Name: "bad\nname"}},
		{"malformed state", ipam.AddressSelector{State: "bad\nstate"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			query, err := ipam.NewAddressQuery(tt.selector)
			if err == nil || query.IsValid() {
				t.Fatal("invalid selector accepted")
			}
		})
	}
}

func TestAddressQuery_Unset(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("unset query performed I/O") })
	var unset ipam.AddressQuery
	if _, err := unset.Filter(); err == nil || unset.IsValid() {
		t.Fatal("zero query was valid")
	}
	for _, seq := range []iter.Seq2[ipam.Address, error]{
		client.GlobalAddresses().Search(t.Context(), unset, bam.ListOptions{}),
		client.Addresses(42).Search(t.Context(), unset, bam.ListOptions{Where: bam.Match("name", "example")}),
	} {
		var count int
		for _, err := range seq {
			count++
			if err == nil {
				t.Fatal("unset query succeeded")
			}
		}
		if count != 1 {
			t.Fatalf("errors returned = %d, want 1", count)
		}
	}
}

func TestClient_LookupNetwork(t *testing.T) {
	t.Parallel()
	const v4 = `{"id":12,"type":"IPv4Network","range":"192.0.2.0/24","configuration":{"id":7}}`
	for _, tt := range []struct {
		name, prefix, kind, row string
		want                    error
	}{
		{"exact", "192.0.2.0/24", "IPv4Network", v4, nil},
		{"IPv6 omitted configuration", "2001:db8::/64", "IPv6Network", `{"id":12,"type":"IPv6Network","range":"2001:0db8::/64"}`, nil},
		{"empty", "192.0.2.0/24", "IPv4Network", "", bam.ErrNotFound},
		{"ambiguous across pages", "192.0.2.0/24", "IPv4Network", v4, bam.ErrAmbiguous},
		{"wrong kind", "192.0.2.0/24", "IPv4Network", `{"id":12,"type":"IPv4Block","range":"192.0.2.0/24"}`, &bam.ProtocolError{}},
		{"wrong configuration", "192.0.2.0/24", "IPv4Network", `{"id":12,"type":"IPv4Network","range":"192.0.2.0/24","configuration":{"id":9}}`, &bam.ProtocolError{}},
		{"wrong prefix", "192.0.2.0/24", "IPv4Network", `{"id":12,"type":"IPv4Network","range":"192.0.2.0/25"}`, &bam.ProtocolError{}},
		{"missing ID", "192.0.2.0/24", "IPv4Network", `{"type":"IPv4Network","range":"192.0.2.0/24"}`, &bam.ProtocolError{}},
		{"bad prefix", "192.0.2.0/24", "IPv4Network", `{"id":12,"type":"IPv4Network","range":"invalid"}`, &bam.ProtocolError{}},
		{"last page failed", "192.0.2.0/24", "IPv4Network", v4, &bam.APIError{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, wantProtocolError := errors.AsType[*bam.ProtocolError](tt.want)
			_, failLastPage := errors.AsType[*bam.APIError](tt.want)
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/networks" {
					t.Errorf("expected global network lookup, got %s %s", r.Method, r.URL.Path)
				}
				q := r.URL.Query()
				for _, f := range []string{`configuration.id:eq(7)`, `range:eq("` + tt.prefix + `")`, `type:eq("` + tt.kind + `")`} {
					if !strings.Contains(q.Get("filter"), f) {
						t.Errorf("missing filter %s", f)
					}
				}
				w.Header().Set("Content-Type", "application/json")
				switch {
				case tt.row == "":
					_, _ = fmt.Fprint(w, `{"count":0,"data":[]}`)
				case failLastPage && q.Get("offset") == "1":
					w.WriteHeader(http.StatusForbidden)
				case (failLastPage || errors.Is(tt.want, bam.ErrAmbiguous)) && q.Get("offset") == "0":
					_, _ = fmt.Fprintf(w, `{"count":1,"data":[%s],"_links":{"next":{"href":"?offset=1"}}}`, tt.row)
				default:
					_, _ = fmt.Fprintf(w, `{"count":1,"data":[%s]}`, tt.row)
				}
			})
			got, err := client.LookupNetwork(t.Context(), 7, netip.MustParsePrefix(tt.prefix))
			switch {
			case wantProtocolError:
				if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
					t.Fatalf("expected protocol error, got %v", err)
				}
			case failLastPage:
				if api, ok := errors.AsType[*bam.APIError](err); !ok || api.StatusCode != http.StatusForbidden {
					t.Fatalf("expected HTTP error, got %v", err)
				}
			default:
				if !errors.Is(err, tt.want) {
					t.Fatalf("got %v, want %v", err, tt.want)
				}
			}
			if err == nil && got.ID != 12 || err != nil && got.ID != 0 {
				t.Fatalf("unexpected result ID %d", got.ID)
			}
		})
	}
}

func TestClient_LookupNetworkInvalid(t *testing.T) {
	t.Parallel()
	client := newClient(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid lookup performed I/O") })
	for _, tt := range []struct {
		name   string
		scope  int64
		prefix netip.Prefix
	}{
		{"zero configuration", 0, netip.MustParsePrefix("192.0.2.0/24")},
		{"host bits", 7, netip.MustParsePrefix("192.0.2.1/24")},
		{"unset prefix", 7, netip.Prefix{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := client.LookupNetwork(t.Context(), tt.scope, tt.prefix); err == nil {
				t.Fatal("invalid lookup succeeded")
			}
		})
	}
}

func TestClient_AddressesByMACSessionChange(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	client, err := bam.New("http://"+server.Listener.Addr().String(), bam.WithBearerToken("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/configurations/7/macAddresses":
			if err := client.Logout(r.Context()); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"count":1,"data":[{"id":19,"type":"MACAddress","address":"aa:bb:cc:00:11:22"}]}`)
		case "/api/v2/sessions/current":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("followed MAC links after session change")
			w.WriteHeader(http.StatusForbidden)
		}
	})
	server.Start()
	mac, err := ipam.ParseMAC("aa:bb:cc:00:11:22")
	if err != nil {
		t.Fatal(err)
	}
	seq := ipam.New(client).AddressesByMAC(t.Context(), 7, mac, bam.ListOptions{})
	if err := consume(seq)(); !errors.Is(err, bam.ErrSessionChanged) {
		t.Fatalf("session switch: %v", err)
	}
}

func TestFindByPrefix_ValidatesUniqueResource(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, path, prefix, row string
		valid                   bool
	}{
		{"network", "networks", "192.0.2.0/24", `{"id":7,"type":"IPv4Network","range":"192.0.2.0/24"}`, true},
		{"wrong network", "networks", "192.0.2.0/24", `{"id":7,"type":"IPv4Network","range":"192.0.2.0/25"}`, false},
		{"network family", "networks", "192.0.2.0/24", `{"id":7,"type":"IPv6Network","range":"192.0.2.0/24"}`, false},
		{"ipv6 block", "blocks", "2001:db8::/32", `{"id":7,"type":"IPv6Block","range":"2001:0db8::/32"}`, true},
		{"block interval", "blocks", "192.0.2.0/24", `{"id":7,"type":"IPv4Block","range":"192.0.2.0-192.0.2.255"}`, true},
		{"last address", "blocks", "0.0.0.0/0", `{"id":7,"type":"IPv4Block","range":"0.0.0.0-255.255.255.255"}`, true},
		{"short interval", "blocks", "192.0.2.0/24", `{"id":7,"type":"IPv4Block","range":"192.0.2.0-192.0.2.254"}`, false},
		{"block missing id", "blocks", "192.0.2.0/24", `{"type":"IPv4Block","range":"192.0.2.0/24"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/blocks/9/"+tt.path {
					t.Errorf("wrong parent: %v", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = fmt.Fprintf(w, `{"count":1,"data":[%s]}`, tt.row)
			})
			prefix := netip.MustParsePrefix(tt.prefix)
			var id int64
			var err error
			if tt.path == "blocks" {
				var block ipam.Block
				block, err = client.Subblocks(9).FindByPrefix(t.Context(), prefix)
				id = block.ID
			} else {
				var network ipam.Network
				network, err = client.Networks(9).FindByPrefix(t.Context(), prefix)
				id = network.ID
			}
			if tt.valid {
				if err != nil || id != 7 {
					t.Fatalf("id=%d, err=%v", id, err)
				}
			} else if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || id != 0 {
				t.Fatalf("contradictory result: id=%d, err=%v", id, err)
			}
		})
	}
}
