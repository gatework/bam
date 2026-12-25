package ipam_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/ipam"
)

func TestNetworkSettingsPreserveUnknownFields(t *testing.T) {
	t.Parallel()
	var writes atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprint(w, `{"id":8,"type":"IPv4Network","range":"192.0.2.0/24","gateway":"192.0.2.1","pingBeforeAssignmentEnabled":true,"dynamicUpdateEnabled":true,"extension":{"keep":true}}`)
			return
		}
		if r.Method != http.MethodPut || r.URL.Path != "/api/v2/networks/8" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body bam.Document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["pingBeforeAssignmentEnabled"]) != "false" || string(body["dynamicUpdateEnabled"]) != "false" || string(body["extension"]) != `{"keep":true}` {
			t.Errorf("network settings=%s", body)
		}
		if _, found := body["pingBeforeAssignEnabled"]; found {
			t.Error("used obsolete 9.5 field name")
		}
		if r.Header.Get("x-bcn-no-gateway") != "true" {
			t.Error("missing gateway removal header")
		}
		writes.Add(1)
		body["gateway"] = json.RawMessage("null")
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	})
	_, err := client.GlobalNetworks().Update(context.Background(), 8, ipam.NetworkChanges{
		PingBeforeAssignmentEnabled: bam.Set(false), DynamicUpdateEnabled: bam.Set(false),
	}, ipam.WithNoGateway(true))
	if err != nil {
		t.Fatal(err)
	}
	if writes.Load() != 1 {
		t.Fatalf("writes=%d", writes.Load())
	}
}

func TestPrefixChangesRejectFamilySwitch(t *testing.T) {
	t.Parallel()
	document := bam.Document{"type": json.RawMessage(`"IPv4Network"`), "range": json.RawMessage(`"192.0.2.0/24"`)}
	if err := (ipam.NetworkChanges{Range: bam.Set(netip.MustParsePrefix("2001:db8::/64"))}).Apply(document); err == nil {
		t.Fatal("accepted family change")
	}
	if err := (ipam.NetworkChanges{Range: bam.Clear[netip.Prefix]()}).Apply(document); err == nil {
		t.Fatal("accepted clearing prefix")
	}
}

func TestNetworkChanges_EffectiveGateway(t *testing.T) {
	t.Parallel()
	moved := bam.Set(netip.MustParsePrefix("198.51.100.0/24"))
	gateway := bam.Set(netip.MustParseAddr("198.51.100.1"))
	const current = `{"id":8,"type":"IPv4Network","range":"192.0.2.0/24","gateway":"192.0.2.1"}`
	for _, tt := range []struct {
		name, document string
		changes        ipam.NetworkChanges
		ok             bool
	}{
		{"new gateway outside saved prefix", current, ipam.NetworkChanges{Gateway: gateway}, false},
		{"saved gateway outside new prefix", current, ipam.NetworkChanges{Range: moved}, false},
		{"move both", current, ipam.NetworkChanges{Range: moved, Gateway: gateway}, true},
		{"no existing gateway", `{"id":8,"type":"IPv4Network","range":"192.0.2.0/24","gateway":null}`, ipam.NetworkChanges{Range: moved}, true},
		{"invalid saved gateway", `{"id":8,"type":"IPv4Network","range":"192.0.2.0/24","gateway":"invalid"}`, ipam.NetworkChanges{Range: moved}, false},
		{"invalid saved range", `{"id":8,"type":"IPv4Network","range":"198.51.100.3/24"}`, ipam.NetworkChanges{Gateway: gateway}, false},
		{"missing range", `{"id":8,"type":"IPv4Network"}`, ipam.NetworkChanges{Gateway: gateway}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var writes atomic.Int32
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = fmt.Fprint(w, tt.document)
					return
				}
				writes.Add(1)
				var body bam.Document
				if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&body) != nil {
					t.Error("expected a full PUT")
					return
				}
				if tt.ok && string(body["range"]) != `"198.51.100.0/24"` {
					t.Error("lost new range")
				}
				if tt.ok && tt.changes.Gateway.IsSet() && string(body["gateway"]) != `"198.51.100.1"` {
					t.Error("lost new gateway")
				}
				_ = json.NewEncoder(w).Encode(body)
			})
			_, err := client.GlobalNetworks().Update(t.Context(), 8, tt.changes)
			if tt.ok && (err != nil || writes.Load() != 1) || !tt.ok && (err == nil || writes.Load() != 0) {
				t.Fatalf("error = %v, PUT count = %d", err, writes.Load())
			}
		})
	}
}
