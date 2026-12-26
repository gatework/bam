package responsepolicy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns/responsepolicy"
)

func TestZones_MixedChildren(t *testing.T) {
	t.Parallel()
	client := newPolicyClient(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/api/v2/views/2/zones" || q.Has("filter") || q.Get("fields") != "id,type" {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":3,"data":[{"id":1,"type":"Zone"},{"id":2,"type":"ExternalHostsZone"},{"id":3,"type":"ResponsePolicyZone"}]}`)
	})
	opts := bam.ListOptions{Fields: []string{"id"}}
	zones := client.Zones(2)
	page, err := zones.Page(t.Context(), opts)
	if err != nil || page.Count != 1 || len(page.Data) != 1 || page.Data[0].ID != 3 {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	var count int
	for zone, err := range zones.All(t.Context(), opts) {
		if err != nil || zone.ID != 3 {
			t.Fatalf("zone=%+v err=%v", zone, err)
		}
		count++
	}
	if count != 1 {
		t.Fatalf("matched %d policy zones", count)
	}
}

func newPolicyClient(t *testing.T, handler http.HandlerFunc) *responsepolicy.Client {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return responsepolicy.New(client)
}

func TestZones_LocalChangeAndRemoval(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name           string
		original       string
		update, remove bool
	}{
		{"local", `{"id":13,"type":"ResponsePolicyZone","responsePolicyZoneType":"LOCAL","responsePolicy":{"id":4},"extension":9007199254740993}`, true, true},
		{"external", `{"id":13,"type":"ResponsePolicyZone","responsePolicyZoneType":"EXTERNAL"}`, false, true},
		{"feed", `{"id":13,"type":"ResponsePolicyZone","responsePolicyZoneType":"FEED"}`, false, true},
		{"ordinary", `{"id":13,"type":"Zone"}`, false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var puts, deletes atomic.Int32
			c := newPolicyClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/zones/13" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, tt.original)
				case http.MethodPut:
					puts.Add(1)
					var body bam.Document
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
						return
					}
					if string(body["responsePolicy"]) != `{"id":11}` || string(body["extension"]) != "9007199254740993" || string(body["responsePolicyZoneType"]) != `"LOCAL"` {
						t.Errorf("invalid change: %v", body)
					}
					_ = json.NewEncoder(w).Encode(body)
				case http.MethodDelete:
					deletes.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected request %s", r.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			changes := responsepolicy.ZoneChanges{PolicyID: bam.Set(int64(11)), Name: bam.Set("updated.example")}
			zone, err := c.GlobalZones().Update(t.Context(), 13, changes)
			if tt.update {
				if err != nil || puts.Load() != 1 || zone.Policy.ID != 11 || zone.Name != "updated.example" {
					t.Fatalf("update=%+v err=%v", zone, err)
				}
			} else if err == nil || puts.Load() != 0 {
				t.Fatalf("allowed update, writes=%d err=%v", puts.Load(), err)
			}
			err = c.GlobalZones().Delete(t.Context(), 13)
			if tt.remove {
				if err != nil || deletes.Load() != 1 {
					t.Fatalf("deletes=%d err=%v", deletes.Load(), err)
				}
			} else if err == nil || deletes.Load() != 0 {
				t.Fatalf("ordinary zone removal attempted err=%v", err)
			}
		})
	}
}
