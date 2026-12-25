package dns_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func TestRoles_MixedChildren(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		parent     string
		selectRole func(*dns.Client, int64) dns.Roles
	}{
		{"zones", (*dns.Client).ZoneRoles},
		{"views", (*dns.Client).ViewRoles},
		{"networks", (*dns.Client).NetworkRoles},
		{"blocks", (*dns.Client).BlockRoles},
	} {
		t.Run(tt.parent, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/"+tt.parent+"/8/deploymentRoles" ||
					q.Has("filter") || q.Get("fields") != "id,type" {
					t.Errorf("unexpected request %s %s", r.Method, r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"count":2,"data":[{"id":2,"type":"DHCPDeploymentRole"},{"id":3,"type":"DNSDeploymentRole"}]}`)
			}))
			t.Cleanup(server.Close)
			roles := tt.selectRole(dns.New(newClient(t, server)), 8)
			opts := bam.ListOptions{Fields: []string{"id"}}
			page, err := roles.Page(t.Context(), opts)
			if err != nil || page.Count != 1 || len(page.Data) != 1 || page.Data[0].ID != 3 {
				t.Fatalf("page=%+v err=%v", page, err)
			}
			var count int
			for role, err := range roles.All(t.Context(), opts) {
				if err != nil || role.ID != 3 {
					t.Fatalf("role=%+v err=%v", role, err)
				}
				count++
			}
			if count != 1 {
				t.Fatalf("matched %d roles", count)
			}
		})
	}
}

func TestRoleItems_Page(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/deploymentRoles" || !strings.Contains(r.URL.Query().Get("filter"), `type:eq("DNSDeploymentRole")`) {
			t.Errorf("unexpected request %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":0,"data":[]}`)
	}))
	t.Cleanup(server.Close)
	if _, err := dns.New(newClient(t, server)).GlobalRoles().Page(t.Context(), bam.ListOptions{}); err != nil {
		t.Fatal(err)
	}
}
