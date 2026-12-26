package bam_test

import (
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
	"github.com/gatework/bam/ipam"
)

type fixtureTransport func(*http.Request) string

func (f fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.Body != nil {
		_ = req.Body.Close()
	}
	return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(f(req)))}, nil
}

func benchClient(b *testing.B, f fixtureTransport) *bam.Client {
	b.Helper()
	client, err := bam.New("https://bam.example.test", bam.WithHTTPClient(&http.Client{Transport: f}))
	if err != nil {
		b.Fatal(err)
	}
	return client
}

func BenchmarkTypedItem(b *testing.B) {
	const body = `{"id":1,"type":"IPv4Address","name":"node","address":"192.0.2.5","state":"STATIC","configuration":{"id":1},"future":{"opaque":[1,2,3]}}`
	items := ipam.New(benchClient(b, func(*http.Request) string { return body })).GlobalAddresses()
	b.ReportAllocs()
	for b.Loop() {
		v, err := items.Get(b.Context(), 1)
		if err != nil || v.ID != 1 {
			b.Fatal(err)
		}
	}
}

func BenchmarkDocumentUpdate(b *testing.B) {
	const body = `{"id":1,"type":"IPv4Address","name":"node","address":"192.0.2.5","state":"STATIC","future":{"opaque":[1,2,3]}}`
	items := bam.NewCollection[ipam.Address](benchClient(b, func(*http.Request) string { return body }), "addresses")
	b.ReportAllocs()
	for b.Loop() {
		_, err := items.Update(b.Context(), 1, func(doc bam.Document) error { return doc.Set("name", "node") })
		if err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkHostAddresses(b *testing.B) {
	for _, n := range []int{1, 1000, 10000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			pages := make(map[string]string)
			for start := 0; start < n; start += 1000 {
				count := min(1000, n-start)
				data := make([]string, count)
				for i := range data {
					data[i] = fmt.Sprintf(`{"id":%d,"type":"IPv4Address","address":"192.0.2.5"}`, start+i+1)
				}
				next := ""
				if start+count < n {
					next = fmt.Sprintf(`,"_links":{"next":{"href":"/api/v2/resourceRecords/7/addresses?limit=1000&offset=%d"}}`, start+count)
				}
				pages[strconv.Itoa(start)] = fmt.Sprintf(`{"count":%d,"data":[%s]%s}`, count, strings.Join(data, ","), next)
			}
			c := dns.New(benchClient(b, func(r *http.Request) string { return pages[r.URL.Query().Get("offset")] }))
			b.ReportAllocs()
			for b.Loop() {
				seen := 0
				for _, err := range c.Addresses(7).All(b.Context(), bam.ListOptions{}) {
					if err != nil {
						b.Fatal(err)
					}
					seen++
				}
				if seen != n {
					b.Fatalf("read %d addresses", seen)
				}
			}
		})
	}
}

func BenchmarkZoneLookup(b *testing.B) {
	for _, depth := range []int{1, 12} {
		b.Run(strconv.Itoa(depth), func(b *testing.B) {
			pages := make(map[string]string)
			path, name := "/api/v2/views/7/zones", "example.test"
			for id := 1; id <= depth; id++ {
				if id != 1 {
					name = "lab." + name
				}
				pages[path] = fmt.Sprintf(`{"count":1,"data":[{"id":%d,"type":"Zone","absoluteName":"%s","view":{"id":7}}]}`, id, name)
				path = fmt.Sprintf("/api/v2/zones/%d/zones", id)
			}
			c := dns.New(benchClient(b, func(r *http.Request) string { return pages[r.URL.Path] }))
			b.ReportAllocs()
			for b.Loop() {
				z, err := c.LookupZone(b.Context(), 7, name)
				if err != nil || z.ID != int64(depth) {
					b.Fatalf("zone ID %d: %v", z.ID, err)
				}
			}
		})
	}
}
