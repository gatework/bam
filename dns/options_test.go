package dns_test

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns"
)

func TestOptions_Create_InvalidSelector(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("invalid option selector reached server")
		w.WriteHeader(http.StatusBadRequest)
	}))
	t.Cleanup(server.Close)
	opts := dns.New(newClient(t, server)).ZoneOptions(2)
	for _, tt := range []struct {
		name       string
		selector   string
		definition *bam.Reference
	}{
		{"none", "", nil},
		{"blank", "  ", nil},
		{"blank with definition", " \t ", &bam.Reference{ID: 3}},
		{"both", "allow-query", &bam.Reference{ID: 3}},
		{"invalid definition", "", &bam.Reference{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec := dns.OptionSpec{Name: tt.selector, Definition: tt.definition, Value: bam.StringsValue()}
			if _, err := opts.Create(t.Context(), spec); err == nil {
				t.Fatal("accepted invalid selector")
			}
		})
	}
}
