package dns_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func TestClient_LookupZone_Traversal(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet || r.URL.Query().Has("filter") {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/v2/views/7/zones":
			if r.URL.Query().Get("offset") == "1" {
				_, _ = io.WriteString(w, `{"count":1,"data":[{"id":10,"type":"Zone","absoluteName":"example.test","view":{"id":7}}]}`)
			} else {
				_, _ = io.WriteString(w, `{"count":1,"data":[{"id":9,"type":"Zone","absoluteName":"other.test","view":{"id":7}}],"_links":{"next":{"href":"?offset=1"}}}`)
			}
		case "/api/v2/zones/10/zones":
			_, _ = io.WriteString(w, `{"count":1,"data":[{"id":11,"type":"Zone","absoluteName":"dev.ops.example.test","view":{"id":7}}]}`)
		default:
			t.Errorf("traversed an unrelated branch: %s", r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	zone, err := dns.New(newClient(t, server)).LookupZone(t.Context(), 7, "DEV.Ops.Example.Test.")
	if err != nil || zone.ID != 11 || calls.Load() != 3 {
		t.Fatalf("zone=%+v err=%v calls=%d", zone, err, calls.Load())
	}
}

func TestClient_LookupZone_BrokenHierarchy(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, root, child string
		want              error
		protocol          bool
	}{
		{"missing", `{"count":0,"data":[]}`, "", bam.ErrNotFound, false},
		{"only ancestor", `{"count":1,"data":[{"id":1,"type":"Zone","absoluteName":"example.test","view":{"id":7}}]}`, `{"count":0,"data":[]}`, bam.ErrNotFound, false},
		{"duplicate", `{"count":2,"data":[{"id":1,"type":"Zone","absoluteName":"ops.example.test","view":{"id":7}},{"id":2,"type":"Zone","absoluteName":"ops.example.test","view":{"id":7}}]}`, "", bam.ErrAmbiguous, false},
		{"wrong view", `{"count":1,"data":[{"id":1,"type":"Zone","absoluteName":"ops.example.test","view":{"id":8}}]}`, "", nil, true},
		{"cycle", `{"count":1,"data":[{"id":1,"type":"Zone","absoluteName":"example.test","view":{"id":7}}]}`, `{"count":1,"data":[{"id":1,"type":"Zone","absoluteName":"example.test","view":{"id":7}}]}`, nil, true},
		{"missing name", `{"count":1,"data":[{"id":1,"type":"Zone","view":{"id":7}}]}`, "", nil, true},
		{"two root dots", `{"count":1,"data":[{"id":1,"type":"Zone","absoluteName":"ops.example.test..","view":{"id":7}}]}`, "", nil, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				body := tt.root
				if r.URL.Path != "/api/v2/views/7/zones" {
					body = tt.child
				}
				_, _ = io.WriteString(w, body)
			}))
			t.Cleanup(server.Close)
			_, err := dns.New(newClient(t, server)).LookupZone(t.Context(), 7, "ops.example.test")
			if tt.protocol {
				if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
					t.Fatalf("want protocol error, got %v", err)
				}
			} else if !errors.Is(err, tt.want) {
				t.Fatalf("got %v, want %v", err, tt.want)
			}
		})
	}
}

func TestClient_LookupZone_InvalidInput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, input string
		viewID      int64
	}{
		{"zero view", "example.test", 0},
		{"negative view", "example.test", -1},
		{"empty name", "", 7},
		{"root only", ".", 7},
		{"surrounding space", " example.test", 7},
		{"empty label", "example..test", 7},
		{"two root dots", "example.test..", 7},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
				t.Error("invalid lookup made an HTTP request")
			}))
			t.Cleanup(server.Close)
			client := dns.New(newClient(t, server))
			if _, err := client.LookupZone(t.Context(), tt.viewID, tt.input); err == nil {
				t.Errorf("accepted invalid lookup %+v", tt)
			}
			if _, err := client.ContainingZone(t.Context(), tt.viewID, tt.input); err == nil {
				t.Errorf("accepted invalid containing zone lookup %+v", tt)
			}
		})
	}
}

func TestClient_ContainingZone(t *testing.T) {
	t.Parallel()
	const top = `{"count":4,"data":[
        {"id":7,"type":"ResponsePolicyZone","absoluteName":"host.dev.ops.example.test","view":{"id":7}},
        {"id":8,"type":"ExternalHostsZone"},
        {"id":9,"type":"Zone","absoluteName":"other.test","view":{"id":7}},
        {"id":10,"type":"Zone","absoluteName":"example.test","view":{"id":7}}
    ]}`
	for _, tt := range []struct {
		name, input string
		id          int64
		calls       int32
		err         error
	}{
		{"apex", "EXAMPLE.TEST.", 10, 1, nil},
		{"deepest matching suffix", "Host.Dev.Ops.Example.Test.", 11, 4, nil},
		{"multi-label zone", "dev.ops.example.test", 11, 3, nil},
		{"matching parent", "host.example.test", 10, 3, nil},
		{"whole labels only", "notexample.test", 0, 1, bam.ErrNotFound},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != http.MethodGet || r.URL.Query().Has("filter") {
					t.Errorf("unexpected query %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v2/views/7/zones":
					_, _ = io.WriteString(w, top)
				case "/api/v2/zones/10/zones":
					if r.URL.Query().Get("offset") == "1" {
						_, _ = io.WriteString(w, `{"count":1,"data":[{"id":11,"type":"Zone","absoluteName":"dev.ops.example.test","view":{"id":7}}]}`)
					} else {
						_, _ = io.WriteString(w, `{"count":1,"data":[{"id":12,"type":"Zone","absoluteName":"sales.example.test","view":{"id":7}}],"_links":{"next":{"href":"?offset=1"}}}`)
					}
				case "/api/v2/zones/11/zones":
					_, _ = io.WriteString(w, `{"count":0,"data":[]}`)
				default:
					t.Errorf("traversed unrelated branch %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			zone, err := dns.New(newClient(t, server)).ContainingZone(t.Context(), 7, tt.input)
			if zone.ID != tt.id || !errors.Is(err, tt.err) || calls.Load() != tt.calls {
				t.Fatalf("zone=%d calls=%d err=%v", zone.ID, calls.Load(), err)
			}
		})
	}
}

func TestClient_ContainingZone_IncompleteHierarchy(t *testing.T) {
	t.Parallel()
	const root = `{"count":1,"data":[{"id":10,"type":"Zone","absoluteName":"example.test","view":{"id":7}}]}`
	const duplicate = `{"count":2,"data":[{"id":10,"type":"Zone","absoluteName":"example.test","view":{"id":7}},{"id":11,"type":"Zone","absoluteName":"EXAMPLE.TEST.","view":{"id":7}}]}`
	const empty = `{"count":0,"data":[]}`
	for _, tt := range []struct {
		name, top, child string
		want             string
	}{
		{"equal specificity", duplicate, empty, "ambiguous"},
		{"one deeper match", duplicate, `{"count":1,"data":[{"id":12,"type":"Zone","absoluteName":"ops.example.test","view":{"id":7}}]}`, "deeper"},
		{"unreadable descendants", root, "", "http"},
		{"repeated ancestor as apex", root, `{"count":1,"data":[{"id":10,"type":"Zone","absoluteName":"ops.example.test","view":{"id":7}}]}`, "protocol"},
		{"incorrect view", root, `{"count":1,"data":[{"id":11,"type":"Zone","absoluteName":"ops.example.test","view":{"id":8}}]}`, "protocol"},
		{"unrelated descendant", root, `{"count":1,"data":[{"id":11,"type":"Zone","absoluteName":"sample.test","view":{"id":7}}]}`, "protocol"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.URL.Path {
				case "/api/v2/views/7/zones":
					_, _ = io.WriteString(w, tt.top)
				case "/api/v2/zones/10/zones":
					if tt.child == "" {
						w.WriteHeader(http.StatusServiceUnavailable)
						return
					}
					_, _ = io.WriteString(w, tt.child)
				case "/api/v2/zones/11/zones":
					_, _ = io.WriteString(w, empty)
				default:
					t.Errorf("unexpected path %s", r.URL)
					w.WriteHeader(http.StatusBadRequest)
				}
			}))
			t.Cleanup(server.Close)
			zone, err := dns.New(newClient(t, server)).ContainingZone(t.Context(), 7, "ops.example.test")
			if tt.want == "deeper" {
				if err != nil || zone.ID != 12 {
					t.Fatalf("zone=%d error=%v", zone.ID, err)
				}
				return
			}
			_, protocol := errors.AsType[*bam.ProtocolError](err)
			_, api := errors.AsType[*bam.APIError](err)
			if zone.ID != 0 || tt.want == "ambiguous" && !errors.Is(err, bam.ErrAmbiguous) || tt.want == "protocol" && !protocol || tt.want == "http" && !api {
				t.Fatalf("zone=%d error=%v", zone.ID, err)
			}
		})
	}
}

func TestClient_ContainingZone_BranchBudget(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/views/7/zones" {
			t.Errorf("unexpected traversal after budget exhaustion: %s", r.URL)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		page := bam.Page[dns.Zone]{Count: 1025, Data: make([]dns.Zone, 1025)}
		for i := range page.Data {
			page.Data[i] = dns.Zone{ID: int64(i + 1), Type: "Zone", AbsoluteName: "example.test", View: bam.Reference{ID: 7}}
		}
		_ = json.NewEncoder(w).Encode(page)
	}))
	t.Cleanup(server.Close)
	zone, err := dns.New(newClient(t, server)).ContainingZone(t.Context(), 7, "app.example.test")
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || zone.ID != 0 {
		t.Fatalf("zone=%d error=%v", zone.ID, err)
	}
}
