package resource_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/internal/resource"
)

func mixedList(t *testing.T, handler http.HandlerFunc) resource.List[bam.Resource] {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return resource.NewList(bam.ChildCollection[bam.Resource](client, "views", 3, "zones"))
}

func resourceType(item bam.Resource) string { return item.Type }

func TestPageOfType(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		items string
		count int
	}{
		{"scoped", `{"id":1,"type":"Other"},{"id":2,"type":"Zone"}`, 1},
		{"empty filtered page", `{"id":1,"type":"Other"},{"id":2,"type":"Other"}`, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			list := mixedList(t, func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/v2/views/3/zones" || q.Get("offset") != "5" || q.Get("limit") != "2" ||
					q.Get("fields") != "id,type" || q.Get("orderBy") != "id" ||
					!strings.Contains(q.Get("filter"), `name:eq("ops")`) || strings.Contains(q.Get("filter"), "type") {
					t.Errorf("unexpected request %s", r.URL)
				}
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"count":2,"data":[`+tt.items+`],"_links":{"next":{"href":"?offset=7"}}}`)
			})
			fields := []string{"id", "sentinel"}
			options := bam.ListOptions{
				Fields: fields[:1], Where: bam.Match("name", "ops"), OrderBy: []string{"id"}, Limit: 2, Offset: 5,
			}
			page, err := resource.PageOfType(t.Context(), list, options, "Zone", resourceType)
			if err != nil || page.Count != tt.count || len(page.Data) != tt.count || page.Data == nil ||
				page.Links["next"].Href != "?offset=7" || fields[1] != "sentinel" {
				t.Fatalf("page=%+v fields=%v error=%v", page, fields, err)
			}
			if tt.count > 0 && page.Data[0].ID != 2 {
				t.Errorf("wrong resource %v", page.Data[0])
			}
		})
	}
}

func TestAllOfType(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	list := mixedList(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		q := r.URL.Query()
		if q.Get("fields") != "id,type" || q.Get("orderBy") != "id" || q.Has("filter") {
			t.Errorf("unexpected query %s", r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		switch q.Get("offset") {
		case "0":
			_, _ = io.WriteString(w, `{"count":1,"data":[{"id":1,"type":"Other"}],"_links":{"next":{"href":"?offset=1"}}}`)
		case "1":
			_, _ = io.WriteString(w, `{"count":3,"data":[{"id":2,"type":"Zone"},{"id":3,"type":"Other"},{"id":4,"type":"Zone"}],"_links":{"next":{"href":"?offset=4"}}}`)
		default:
			w.WriteHeader(http.StatusServiceUnavailable)
		}
	})
	options := bam.ListOptions{Fields: []string{"id", "type"}, OrderBy: []string{"id"}}
	all := resource.AllOfType(t.Context(), list, options, "Zone", resourceType)
	options.Fields[0] = "name"
	options.OrderBy[0] = "name"
	if calls.Load() != 0 {
		t.Fatal("iterator was not lazy")
	}
	for item, err := range all {
		if err != nil || item.ID != 2 {
			t.Fatalf("item=%v err=%v", item, err)
		}
		break
	}
	if calls.Load() != 2 {
		t.Fatalf("early exit requests=%d", calls.Load())
	}
	var ids []int64
	var failure error
	for item, err := range all {
		if err != nil {
			failure = err
			break
		}
		ids = append(ids, item.ID)
	}
	api, ok := errors.AsType[*bam.APIError](failure)
	if !ok || api.StatusCode != http.StatusServiceUnavailable || !slices.Equal(ids, []int64{2, 4}) {
		t.Fatalf("ids=%v error=%v", ids, failure)
	}
}

func TestPageOfType_MissingDiscriminator(t *testing.T) {
	t.Parallel()
	list := mixedList(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Has("fields") {
			t.Error("unexpected projection")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"count":1,"data":[{"id":1}]}`)
	})
	page, err := resource.PageOfType(t.Context(), list, bam.ListOptions{}, "Zone", resourceType)
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || len(page.Data) > 0 {
		t.Fatalf("page=%v error=%v", page, err)
	}
	_, err = resource.One(resource.AllOfType(t.Context(), list, bam.ListOptions{}, "Zone", resourceType))
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
		t.Fatalf("iterator error=%v", err)
	}
}
