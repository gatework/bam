package dns_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func TestZones_MixedPages(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/views/7/zones" || q.Has("filter") || q.Get("fields") != "id,type" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		if q.Get("offset") == "0" {
			_, _ = io.WriteString(w, `{"count":2,"data":[{"id":1,"type":"ExternalHostsZone"},{"id":2,"type":"ResponsePolicyZone"}],"_links":{"next":{"href":"?offset=2"}}}`)
			return
		}
		_, _ = io.WriteString(w, `{"count":2,"data":[{"id":3,"type":"Zone"},{"id":4,"type":"OtherZone"}]}`)
	}))
	t.Cleanup(server.Close)
	zones := dns.New(newClient(t, server)).Zones(7)
	opts := bam.ListOptions{Fields: []string{"id"}}
	page, err := zones.Page(t.Context(), opts)
	if err != nil || page.Count != 0 || len(page.Data) != 0 || page.Links["next"].Href != "?offset=2" {
		t.Fatalf("page=%+v err=%v", page, err)
	}
	var count int
	for z, err := range zones.All(t.Context(), opts) {
		if err != nil || z.ID != 3 || z.Type != "Zone" {
			t.Fatalf("zone=%+v err=%v", z, err)
		}
		count++
	}
	if count != 1 {
		t.Fatalf("matched %d ordinary zones", count)
	}
}
