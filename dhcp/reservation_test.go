package dhcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dhcp"
	"github.com/gatework/bam/ipam"
)

func TestReservationBindingLifecycle(t *testing.T) {
	t.Parallel()
	var mutations atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet && r.URL.Path == "/api/v2/addresses/8" {
			_, _ = fmt.Fprint(w, `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"id":19,"type":"MACAddress"},"opaque":9007199254740993}`)
			return
		}
		if r.Method == http.MethodDelete && r.URL.Path == "/api/v2/addresses/8" {
			mutations.Add(1)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if r.URL.Path != "/api/v2/networks/7/addresses" && r.URL.Path != "/api/v2/addresses/8" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		var body bam.Document
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
		}
		if string(body["type"]) != `"IPv4Address"` || string(body["state"]) != `"DHCP_RESERVED"` {
			t.Errorf("not a DHCP binding: %s", body)
		}
		var mac struct{ ID int64 }
		if err := json.Unmarshal(body["macAddress"], &mac); err != nil {
			t.Error(err)
		}
		if r.Method == http.MethodPut {
			if mac.ID != 20 || string(body["opaque"]) != "9007199254740993" {
				t.Errorf("update lost binding or opaque field: %s", body)
			}
		} else if mac.ID != 19 {
			t.Errorf("create MAC = %d", mac.ID)
		}
		body["id"] = json.RawMessage("8")
		mutations.Add(1)
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	})
	ctx := context.Background()
	bindings := client.GlobalReservations()
	if _, err := client.Reservations(7).Create(ctx, dhcp.ReservationSpec{Address: netip.MustParseAddr("192.0.2.20"), MAC: ipam.MACReference{ID: 19}}); err != nil {
		t.Fatal(err)
	}
	if _, err := bindings.Update(ctx, 8, dhcp.ReservationChanges{MAC: bam.Set(ipam.MACReference{ID: 20})}); err != nil {
		t.Fatal(err)
	}
	if err := bindings.Delete(ctx, 8); err != nil {
		t.Fatal(err)
	}
	if mutations.Load() != 3 {
		t.Fatalf("mutations=%d", mutations.Load())
	}
}

func TestReservationsRejectOtherAllocationStates(t *testing.T) {
	t.Parallel()
	var mutations atomic.Int32
	client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mutations.Add(1)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprint(w, `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"STATIC"}`)
	})
	ctx := context.Background()
	bindings := client.GlobalReservations()
	if _, err := bindings.Get(ctx, 8); err == nil {
		t.Error("read accepted a static allocation")
	}
	if _, err := bindings.Update(ctx, 8, dhcp.ReservationChanges{Name: bam.Set("unexpected")}); err == nil {
		t.Error("update accepted a static allocation")
	}
	if err := bindings.Delete(ctx, 8); err == nil {
		t.Error("delete accepted a static allocation")
	}
	if _, err := client.Reservations(7).Create(ctx, dhcp.ReservationSpec{Address: netip.MustParseAddr("192.0.2.20")}); err == nil {
		t.Error("create accepted missing MAC")
	}
	if mutations.Load() != 0 {
		t.Fatalf("unexpected mutations=%d", mutations.Load())
	}
}

func TestReservations_VerifyReceipt(t *testing.T) {
	t.Parallel()
	const original = `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"id":19,"type":"MACAddress"}}`
	const wrongIP = `{"id":8,"type":"IPv4Address","address":"192.0.2.21","state":"DHCP_RESERVED","macAddress":{"id":20}}`
	const wrongState = `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"RESERVED","macAddress":{"id":20}}`
	const wrongMAC = `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"address":"00:11:22:33:44:66"}}`
	const noIP = `{"id":8,"type":"IPv4Address","state":"DHCP_RESERVED","macAddress":{"id":20}}`
	const ok = `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"id":20}}`
	mac, err := ipam.ParseMAC("00:11:22:33:44:55")
	if err != nil {
		t.Fatal(err)
	}
	byAddress := ipam.MACReference{Address: mac}
	byID := ipam.MACReference{ID: 20}
	for _, tt := range []struct {
		name, operation, reply string
		mac                    ipam.MACReference
		success                bool
	}{
		{"assign wrong IP", "create", wrongIP, byID, false},
		{"assign wrong MAC", "create", wrongMAC, byAddress, false},
		{"assign wrong state", "create", wrongState, byID, false},
		{"next confirmation", "next", ok, byID, true},
		{"next missing IP", "next", noIP, byID, false},
		{"next wrong MAC ID", "next", original, byID, false},
		{"next wrong state", "next", wrongState, byID, false},
		{"update wrong IP", "update", wrongIP, byID, false},
		{"update wrong state", "update", wrongState, byID, false},
		{"update wrong MAC", "update", wrongMAC, byAddress, false},
		{"update wrong MAC ID", "update", original, byID, false},
		{"update missing IP", "update", noIP, byID, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var requests, writes atomic.Int32
			method := http.MethodPost
			total := int32(1)
			if tt.operation == "update" {
				method = http.MethodPut
				total = 2
			}
			client := newClient(t, func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodGet {
					_, _ = fmt.Fprint(w, original)
					return
				}
				writes.Add(1)
				if r.Method != method {
					t.Errorf("method = %s", r.Method)
				}
				_, _ = fmt.Fprint(w, tt.reply)
			})
			reservations := client.Reservations(7)
			var got ipam.Address
			var err error
			switch tt.operation {
			case "create":
				got, err = reservations.Create(t.Context(), dhcp.ReservationSpec{Address: netip.MustParseAddr("192.0.2.20"), MAC: tt.mac})
			case "next":
				got, err = reservations.AllocateNext(t.Context(), "clients", tt.mac)
			case "update":
				got, err = client.GlobalReservations().Update(t.Context(), 8, dhcp.ReservationChanges{MAC: bam.Set(tt.mac)})
			}
			if requests.Load() != total || writes.Load() != 1 {
				t.Fatalf("requests = %d, writes = %d", requests.Load(), writes.Load())
			}
			if tt.success {
				if err != nil || got.ID != 8 {
					t.Fatalf("id = %d, error = %v", got.ID, err)
				}
				return
			}
			if protocol, ok := errors.AsType[*bam.ProtocolError](err); !ok || protocol.Method != method || got.ID != 0 {
				t.Fatalf("id = %d, error = %v, want empty result and protocol error", got.ID, err)
			}
		})
	}
}

func TestReservations_DeleteSessionChange(t *testing.T) {
	t.Parallel()
	server := httptest.NewUnstartedServer(nil)
	t.Cleanup(server.Close)
	client, err := bam.New("http://"+server.Listener.Addr().String(), bam.WithBearerToken("fixture"))
	if err != nil {
		t.Fatal(err)
	}
	server.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodGet:
			if err := client.Logout(r.Context()); err != nil {
				t.Error(err)
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = fmt.Fprint(w, `{"id":8,"type":"IPv4Address","address":"192.0.2.20","state":"DHCP_RESERVED","macAddress":{"id":19}}`)
		case http.MethodPatch:
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("deleted reservation after session change")
			w.WriteHeader(http.StatusForbidden)
		}
	})
	server.Start()
	err = dhcp.New(client).GlobalReservations().Delete(t.Context(), 8)
	if !errors.Is(err, bam.ErrSessionChanged) {
		t.Fatalf("session switch: %v", err)
	}
}
