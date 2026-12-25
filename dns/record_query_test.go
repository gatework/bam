package dns_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func TestRecordQueryKeepsScopeAndRejectsAmbiguousLookup(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/resourceRecords" {
			t.Errorf("path = %s", r.URL.Path)
		}
		filter := r.URL.Query().Get("filter")
		for _, clause := range []string{`configuration.id:eq(11)`, `absoluteName:eq("www.example.test")`, `type:eq("AliasRecord")`, `linkedRecord.id:eq(42)`} {
			if !strings.Contains(filter, clause) {
				t.Errorf("filter %q missing %q", filter, clause)
			}
		}
		if r.URL.Query().Get("limit") != "2" {
			t.Errorf("lookup limit = %s", r.URL.Query().Get("limit"))
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":2,"data":[{"id":77,"type":"AliasRecord"},{"id":78,"type":"AliasRecord"}]}`)
	}))
	t.Cleanup(server.Close)
	query, err := dns.NewRecordQuery(dns.RecordSelector{
		ConfigurationID: 11, AbsoluteName: "www.example.test", Kind: dns.Alias, LinkedRecordID: 42,
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = dns.New(newClient(t, server)).GlobalRecords().Find(t.Context(), query)
	if !errors.Is(err, bam.ErrAmbiguous) {
		t.Fatalf("error = %v, want ambiguous lookup", err)
	}
}

func TestRecordsByIPFollowsAddressLinksAndPreservesQueryInput(t *testing.T) {
	t.Parallel()
	requests := make(chan string, 3)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests <- r.Method + " " + r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/addresses" {
			filter := r.URL.Query().Get("filter")
			if !strings.Contains(filter, `configuration.id:eq(11)`) || !strings.Contains(filter, `address:eq("192.0.2.8")`) {
				t.Errorf("address filter = %s", filter)
			}
			_, _ = io.WriteString(w, `{"count":2,"data":[{"id":88,"type":"IPv4Address","address":"192.0.2.8"},{"id":89,"type":"IPv4Address","address":"192.0.2.8"}]}`)
			return
		}
		if r.URL.Path != "/api/v2/addresses/88/resourceRecords" && r.URL.Path != "/api/v2/addresses/89/resourceRecords" {
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		if r.URL.Query().Get("fields") != "name,id" {
			t.Errorf("fields = %s", r.URL.Query().Get("fields"))
		}
		_, _ = io.WriteString(w, `{"count":1,"data":[{"id":77,"name":"host"}]}`)
	}))
	t.Cleanup(server.Close)
	fields := make([]string, 1, 3)
	fields[0] = "name"
	var ids []int64
	for record, err := range dns.New(newClient(t, server)).RecordsByIP(
		context.Background(), 11, netip.MustParseAddr("192.0.2.8"), bam.ListOptions{Fields: fields}) {
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, record.ID)
	}
	if !reflect.DeepEqual(ids, []int64{77}) {
		t.Fatalf("ids = %v", ids)
	}
	if fields[:cap(fields)][1] != "" {
		t.Fatal("caller's fields backing array was mutated")
	}
	for _, want := range []string{"GET /api/v2/addresses", "GET /api/v2/addresses/88/resourceRecords", "GET /api/v2/addresses/89/resourceRecords"} {
		if got := <-requests; got != want {
			t.Errorf("request = %s, want %s", got, want)
		}
	}
}

func TestRecordsByIPStopsWhenCallerStops(t *testing.T) {
	t.Parallel()
	var calls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/addresses" {
			_, _ = io.WriteString(w, `{"count":1,"data":[{"id":88,"type":"IPv4Address","address":"192.0.2.8"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"count":1,"data":[{"id":77,"type":"HostRecord"}],"_links":{"next":{"href":"?offset=1"}}}`)
	}))
	t.Cleanup(server.Close)
	for _, err := range dns.New(newClient(t, server)).RecordsByIP(context.Background(), 11, netip.MustParseAddr("192.0.2.8"), bam.ListOptions{}) {
		if err != nil {
			t.Fatal(err)
		}
		break
	}
	if calls.Load() != 2 {
		t.Fatalf("requests = %d, want 2", calls.Load())
	}
}

func TestRecordsByIPRejectsMissingAssociationID(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/api/v2/addresses" {
			_, _ = io.WriteString(w, `{"count":1,"data":[{"id":88,"type":"IPv4Address","address":"192.0.2.8"}]}`)
			return
		}
		_, _ = io.WriteString(w, `{"count":1,"data":[{"type":"HostRecord","name":"host"}]}`)
	}))
	t.Cleanup(server.Close)
	var foundError bool
	for record, err := range dns.New(newClient(t, server)).RecordsByIP(context.Background(), 11, netip.MustParseAddr("192.0.2.8"), bam.ListOptions{}) {
		if err == nil {
			t.Fatalf("invalid record association accepted: %#v", record)
		}
		foundError = true
	}
	if !foundError {
		t.Fatal("missing id was silently discarded")
	}
}

func TestNewRecordQuery_InvalidInput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		selector dns.RecordSelector
	}{
		{"empty", dns.RecordSelector{}},
		{"negative configuration", dns.RecordSelector{ConfigurationID: -1, Name: "www"}},
		{"negative target", dns.RecordSelector{LinkedRecordID: -2}},
		{"blank name", dns.RecordSelector{Name: "  "}},
		{"blank absolute name", dns.RecordSelector{AbsoluteName: " "}},
		{"blank type", dns.RecordSelector{RecordType: " "}},
		{"blank kind", dns.RecordSelector{Kind: " "}},
		{"invalid filter", dns.RecordSelector{AbsoluteName: "invalid\nname"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			q, err := dns.NewRecordQuery(tt.selector)
			if err == nil || q.IsValid() || q != (dns.RecordQuery{}) {
				t.Fatalf("invalid query accepted %+v err=%v", q, err)
			}
		})
	}
}

func TestRecords_UnsetQuery(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Error("unset query reached server")
	}))
	t.Cleanup(server.Close)
	records := dns.New(newClient(t, server)).Records(1)
	if _, err := records.Find(t.Context(), dns.RecordQuery{}); err == nil {
		t.Fatal("Find accepted unset query")
	}
	var count int
	for _, err := range records.Search(t.Context(), dns.RecordQuery{}, bam.ListOptions{Where: bam.Match("name", "host")}) {
		count++
		if err == nil {
			t.Fatal("Search accepted unset query")
		}
	}
	if count != 1 {
		t.Fatalf("Search returned %d errors", count)
	}
}

func TestRecords_Search_Snapshot(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if r.URL.Path != "/api/v2/zones/5/resourceRecords" || q.Get("limit") != "11" || q.Get("offset") != "4" || q.Get("fields") != "id" || q.Get("orderBy") != "name" {
			t.Errorf("unexpected request %s", r.URL)
		}
		for _, clause := range []string{`name:eq("host")`, `type:eq("GenericRecord")`, `recordType:eq("CAA")`, `configuration.id:eq(11)`} {
			if !strings.Contains(q.Get("filter"), clause) {
				t.Errorf("missing clause %s", clause)
			}
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":1,"data":[{"id":3}]}`)
	}))
	t.Cleanup(server.Close)
	sel := dns.RecordSelector{Name: "host", Kind: dns.Generic, RecordType: "CAA"}
	q, err := dns.NewRecordQuery(sel)
	if err != nil || !q.IsValid() {
		t.Fatalf("query=%v err=%v", q, err)
	}
	sel.Name = "changed"
	opts := bam.ListOptions{Where: bam.MatchID("configuration.id", 11), Limit: 11, Offset: 4, Fields: []string{"id"}, OrderBy: []string{"name"}}
	seq := dns.New(newClient(t, server)).Records(5).Search(t.Context(), q, opts)
	opts.Fields[0], opts.OrderBy[0] = "name", "id"
	if calls.Load() != 0 {
		t.Fatal("eager search")
	}
	for range 2 {
		var count int
		for record, err := range seq {
			count++
			if err != nil || record.ID != 3 {
				t.Fatalf("got record ID %d, err=%v", record.ID, err)
			}
		}
		if count != 1 {
			t.Fatalf("got %d records", count)
		}
	}
}

func TestRecords_Find_FollowsNext(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"duplicate", "page failure", "unique", "missing"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/v2/zones/3/resourceRecords" || !strings.Contains(q.Get("filter"), `name:eq("host")`) || q.Has("fields") {
					t.Errorf("unexpected request %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				if q.Get("offset") == "0" {
					if q.Get("limit") != "2" {
						t.Errorf("limit=%s", q.Get("limit"))
					}
					if name == "missing" {
						_, _ = io.WriteString(w, `{"count":0,"data":[]}`)
						return
					}
					_, _ = io.WriteString(w, `{"count":1,"data":[{"id":42,"type":"HostRecord"}],"_links":{"next":{"href":"?offset=1"}}}`)
					return
				}
				switch name {
				case "duplicate":
					_, _ = io.WriteString(w, `{"count":1,"data":[{"id":7,"type":"HostRecord"}],"_links":{"next":{"href":"?offset=2"}}}`)
				case "page failure":
					w.WriteHeader(http.StatusServiceUnavailable)
				default:
					_, _ = io.WriteString(w, `{"count":0,"data":[]}`)
				}
				if q.Get("offset") != "1" {
					t.Errorf("unexpected request %s", r.URL)
				}
			}))
			t.Cleanup(server.Close)
			q, err := dns.NewRecordQuery(dns.RecordSelector{Name: "host"})
			if err != nil {
				t.Fatal(err)
			}
			record, err := dns.New(newClient(t, server)).Records(3).Find(t.Context(), q)
			if name == "unique" {
				if err != nil || record.ID != 42 {
					t.Fatalf("got id=%d err=%v", record.ID, err)
				}
				return
			}
			_, api := errors.AsType[*bam.APIError](err)
			if record.ID != 0 || name == "duplicate" && !errors.Is(err, bam.ErrAmbiguous) || name == "page failure" && !api || name == "missing" && !errors.Is(err, bam.ErrNotFound) {
				t.Fatalf("got id=%d err=%v", record.ID, err)
			}
		})
	}
}

func TestRecordsByIPRejectsContradictionsBeforeLinks(t *testing.T) {
	t.Parallel()
	for name, item := range map[string]string{
		"address":       `{"id":3,"type":"IPv4Address","address":"192.0.2.9"}`,
		"type":          `{"id":3,"type":"IPv6Address","address":"192.0.2.8"}`,
		"configuration": `{"id":3,"type":"IPv4Address","address":"192.0.2.8","configuration":{"id":12}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"count":1,"data":[`+item+`]}`)
			}))
			t.Cleanup(server.Close)
			for _, err := range dns.New(newClient(t, server)).RecordsByIP(t.Context(), 11, netip.MustParseAddr("192.0.2.8"), bam.ListOptions{}) {
				if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || calls.Load() != 1 {
					t.Fatalf("err=%v requests=%d", err, calls.Load())
				}
				return
			}
			t.Fatal("contradictory address was ignored")
		})
	}
}
