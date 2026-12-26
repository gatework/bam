package accesscontrol_test

import (
	"context"
	"encoding/json"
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
	"github.com/gatework/bam/dns/accesscontrol"
)

func TestACLOrderBindingAndInheritance(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		var body bam.Document
		if r.Method == http.MethodPost || r.Method == http.MethodPut {
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
		}
		switch r.Method + " " + r.URL.Path {
		case "POST /api/v2/configurations/1/accessControlLists":
			var got []string
			if err := json.Unmarshal(body["matchElements"], &got); err != nil {
				t.Error(err)
			}
			if !reflect.DeepEqual(got, []string{"!192.0.2.0/24", "any"}) {
				t.Errorf("match order=%v", got)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":11,"type":"ACL","name":"allowed-clients","matchElements":["!192.0.2.0/24","any"]}`)
		case "GET /api/v2/accessControlLists/11":
			_, _ = io.WriteString(w, `{"id":11,"type":"ACL","name":"allowed-clients","matchElements":["!192.0.2.0/24","any"],"future":false}`)
		case "PUT /api/v2/accessControlLists/11":
			if string(body["future"]) != "false" || string(body["matchElements"]) != `["!192.0.2.8","any"]` {
				t.Errorf("ACL update=%v", body)
			}
			_ = json.NewEncoder(w).Encode(body)
		case "POST /api/v2/views/2/deploymentOptions":
			if string(body["type"]) != `"DNSOption"` || string(body["name"]) != `"allow-query"` || string(body["value"]) != `["allowed-clients"]` {
				t.Errorf("binding=%v", body)
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"id":12,"type":"DNSOption","name":"allow-query","value":["allowed-clients"],"serverScope":{"id":5}}`)
		case "GET /api/v2/deploymentOptions/12":
			_, _ = io.WriteString(w, `{"id":12,"type":"DNSOption","name":"allow-query","value":["allowed-clients"],"serverScope":{"id":5},"future":9007199254740993}`)
		case "PUT /api/v2/deploymentOptions/12":
			if string(body["serverScope"]) != "null" || string(body["value"]) != `["allowed-clients"]` || string(body["future"]) != "9007199254740993" {
				t.Errorf("option update=%v", body)
			}
			_ = json.NewEncoder(w).Encode(body)
		case "DELETE /api/v2/deploymentOptions/12", "DELETE /api/v2/accessControlLists/11":
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	c, err := bam.New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	lists := accesscontrol.New(c).GlobalLists()
	acl, err := accesscontrol.New(c).Lists(1).Create(ctx, accesscontrol.Spec{Name: "allowed-clients", MatchElements: []accesscontrol.Element{accesscontrol.Not(accesscontrol.Network(netip.MustParsePrefix("192.0.2.0/24"))), accesscontrol.Any()}})
	if err != nil {
		t.Fatal(err)
	}
	_, err = lists.Update(ctx, acl.ID, accesscontrol.Changes{MatchElements: bam.Set([]accesscontrol.Element{accesscontrol.Not(accesscontrol.Address(netip.MustParseAddr("192.0.2.8"))), accesscontrol.Any()})})
	if err != nil {
		t.Fatal(err)
	}
	spec, err := accesscontrol.AllowQuery(accesscontrol.Named(acl.Name))
	if err != nil {
		t.Fatal(err)
	}
	options := dns.New(c).GlobalOptions()
	option, err := dns.New(c).ViewOptions(2).Create(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	_, err = options.Update(ctx, option.ID, dns.OptionChanges{ServerScope: bam.Clear[bam.Reference]()})
	if err != nil {
		t.Fatal(err)
	}
	if err := options.RestoreInheritance(ctx, option.ID); err != nil {
		t.Fatal(err)
	}
	if err := lists.Delete(ctx, acl.ID); err != nil {
		t.Fatal(err)
	}
}

func TestACLInvalidElementsAreRejected(t *testing.T) {
	t.Parallel()
	for _, element := range []accesscontrol.Element{{}, accesscontrol.Address(netip.Addr{}), accesscontrol.Network(netip.MustParsePrefix("192.0.2.3/24")), accesscontrol.Named("bad;any")} {
		if _, err := accesscontrol.AllowQuery(element); err == nil {
			t.Fatal("invalid match accepted")
		}
	}
	if _, err := accesscontrol.AllowQuery(); err == nil {
		t.Fatal("empty query ACL accepted")
	}
}

func TestLists_KeepMatchOrderWhenRenaming(t *testing.T) {
	t.Parallel()
	const original = `{"id":23,"type":"ACL","name":"staff","matchElements":["!key branch","new-expression","localnets","any"],"future":9007199254740993}`
	var writes atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.Method + " " + r.URL.Path {
		case "GET /api/v2/configurations/7/accessControlLists":
			if !strings.Contains(r.URL.Query().Get("filter"), `name:eq("staff")`) {
				t.Errorf("missing name filter %s", r.URL)
			}
			_, _ = io.WriteString(w, `{"count":1,"data":[`+original+`]}`)
		case "GET /api/v2/accessControlLists/23":
			_, _ = io.WriteString(w, original)
		case "PUT /api/v2/accessControlLists/23":
			writes.Add(1)
			var body bam.Document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if string(body["matchElements"]) != `["!key branch","new-expression","localnets","any"]` || string(body["future"]) != "9007199254740993" {
				t.Error("ACL order, unmodeled expression or extension lost")
			}
			_ = json.NewEncoder(w).Encode(body)
		case "POST /api/v2/views/8/deploymentOptions":
			writes.Add(1)
			var body bam.Document
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Error(err)
				return
			}
			if string(body["name"]) != `"allow-recursion"` || string(body["value"]) != `["!key branch","trusted","localhost","localnets","none"]` {
				t.Errorf("unexpected binding %v", body)
			}
			body["id"] = json.RawMessage("42")
			_ = json.NewEncoder(w).Encode(body)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	t.Cleanup(server.Close)
	c, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	acl := accesscontrol.New(c)
	list, err := acl.Lists(7).Find(t.Context(), "staff")
	if err != nil || list.ID != 23 || len(list.MatchElements) != 4 || list.MatchElements[1].String() != "new-expression" {
		t.Fatalf("ACL=%+v err=%v", list, err)
	}
	changed, err := acl.GlobalLists().Update(t.Context(), list.ID, accesscontrol.Changes{Name: bam.Set("trusted")})
	if err != nil || changed.Name != "trusted" {
		t.Fatalf("rename=%+v err=%v", changed, err)
	}
	elements := []accesscontrol.Element{
		accesscontrol.Not(accesscontrol.Key("branch")), accesscontrol.Named(changed.Name),
		accesscontrol.Localhost(), accesscontrol.Localnets(), accesscontrol.None(),
	}
	option, err := accesscontrol.AllowRecursion(elements...)
	if err != nil {
		t.Fatal(err)
	}
	elements[0] = accesscontrol.Any()
	if _, err := dns.New(c).ViewOptions(8).Create(t.Context(), option); err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 2 {
		t.Fatalf("got %d writes", writes.Load())
	}
}

func TestLists_RejectInvalidChanges(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/accessControlLists/13" {
			t.Errorf("unexpected mutation %s %s", r.Method, r.URL)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":13,"type":"ACL","name":"site","matchElements":["any"]}`)
	}))
	t.Cleanup(server.Close)
	c, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	lists := accesscontrol.New(c).GlobalLists()
	for _, tt := range []struct {
		name   string
		change accesscontrol.Changes
	}{
		{"blank name", accesscontrol.Changes{Name: bam.Set(" ")}},
		{"null elements", accesscontrol.Changes{MatchElements: bam.Clear[[]accesscontrol.Element]()}},
		{"empty elements", accesscontrol.Changes{MatchElements: bam.Set([]accesscontrol.Element{})}},
		{"invalid element", accesscontrol.Changes{MatchElements: bam.Set([]accesscontrol.Element{{}})}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := lists.Update(t.Context(), 13, tt.change); err == nil {
				t.Fatal("invalid update succeeded")
			}
		})
	}
}
