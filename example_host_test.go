package bam_test

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/ipam"
)

// Example_host shows a new, empty fixture. Production callers must preflight
// conflicts, persist uncertain writes and decide on deployment independently.
func Example_host() {
	const allocation = `{"id":32,"type":"IPv4Address","state":"STATIC","address":"192.0.2.15"}`
	const record = `{"id":61,"type":"HostRecord","absoluteName":"app.example.test","reverseRecord":false}`
	responses := map[string]string{
		"GET /api/v2/networks":                     `{"count":1,"data":[{"id":3,"type":"IPv4Network","range":"192.0.2.0/24","configuration":{"id":1}}]}`,
		"GET /api/v2/views/7/zones":                `{"count":1,"data":[{"id":5,"type":"Zone","absoluteName":"example.test","view":{"id":7}}]}`,
		"GET /api/v2/zones/5/zones":                `{"count":0,"data":[]}`,
		"POST /api/v2/networks/3/addresses":        allocation,
		"POST /api/v2/zones/5/resourceRecords":     record,
		"GET /api/v2/networks/3/addresses":         `{"count":1,"data":[` + allocation + `]}`,
		"GET /api/v2/zones/5/resourceRecords":      `{"count":1,"data":[` + record + `]}`,
		"GET /api/v2/resourceRecords/61/addresses": `{"count":1,"data":[` + allocation + `]}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body, ok := responses[r.Method+" "+r.URL.Path]
		if !ok {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, _ = io.WriteString(w, body)
	}))
	defer server.Close()
	c, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		panic(err)
	}
	defer c.CloseIdleConnections()
	if err = addExampleHost(c.BindSession(context.Background()), c); err != nil {
		panic(err)
	}
	// Output: app.example.test 192.0.2.15 STATIC
}

func addExampleHost(ctx context.Context, c *bam.Client) error {
	const name = "app.example.test"
	prefix := netip.MustParsePrefix("192.0.2.0/24")
	space, names := ipam.New(c), dns.New(c)
	network, err := space.LookupNetwork(ctx, 1, prefix)
	if err != nil {
		return err
	}
	zone, err := names.ContainingZone(ctx, 7, name)
	if err != nil {
		return err
	}
	query, err := dns.NewRecordQuery(dns.RecordSelector{AbsoluteName: name, Kind: dns.Host})
	if err != nil {
		return err
	}
	addresses, records := space.Addresses(network.ID), names.Records(zone.ID)
	assigned, err := addresses.AllocateNext(ctx, ipam.NextAddressSpec{Name: name})
	if err != nil {
		return err
	}
	if !prefix.Contains(assigned.Address) || assigned.State != ipam.StateStatic {
		return fmt.Errorf("unexpected allocation")
	}
	ip, err := addresses.FindByIP(ctx, assigned.Address)
	if err != nil {
		return err
	}
	if ip.ID != assigned.ID || ip.State != ipam.StateStatic {
		return fmt.Errorf("allocation changed")
	}
	created, err := records.Create(ctx, dns.HostRecordSpec{Name: "app", Addresses: []netip.Addr{ip.Address}}, bam.WriteHeader("x-bcn-auto-create-network", "false"))
	if err != nil {
		return err
	}
	host, err := records.Find(ctx, query)
	if err != nil {
		return err
	}
	if host.ID != created.ID || host.Type != string(dns.Host) || host.AbsoluteName != name {
		return fmt.Errorf("unexpected host")
	}
	count := 0
	for a, err := range names.Addresses(host.ID).All(ctx, bam.ListOptions{}) {
		if err != nil {
			return err
		}
		if a.ID != ip.ID || a.Address != ip.Address {
			return fmt.Errorf("unexpected association")
		}
		count++
	}
	if count != 1 {
		return fmt.Errorf("expected one association")
	}
	fmt.Println(host.AbsoluteName, ip.Address, ip.State)
	return nil
}
