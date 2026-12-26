package responsepolicy_test

import (
	"encoding/json"
	"io"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/dns/responsepolicy"
)

func TestPolicies_Update_RedirectTarget(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name     string
		original string
		changes  responsepolicy.Changes
		action   responsepolicy.Action
		target   string
	}{
		{"blocklist with target", `"policyType":"BLOCKLIST"`, responsepolicy.Changes{RedirectTarget: bam.Set("sink.example")}, "", ""},
		{"retained target after transition", `"policyType":"REDIRECT","redirectTarget":"sink.example"`, responsepolicy.Changes{Action: bam.Set(responsepolicy.Allowlist)}, "", ""},
		{"missing target", `"policyType":"BLACKHOLE"`, responsepolicy.Changes{Action: bam.Set(responsepolicy.Redirect)}, "", ""},
		{"blank target", `"policyType":"REDIRECT","redirectTarget":"sink.example"`, responsepolicy.Changes{RedirectTarget: bam.Set(" ")}, "", ""},
		{"change to redirect", `"policyType":"BLOCKLIST"`, responsepolicy.Changes{Action: bam.Set(responsepolicy.Redirect), RedirectTarget: bam.Set("sink.example")}, responsepolicy.Redirect, "sink.example"},
		{"preserve target", `"policyType":"REDIRECT","redirectTarget":"sink.example"`, responsepolicy.Changes{TTL: bam.Set(int64(0))}, responsepolicy.Redirect, "sink.example"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var writes atomic.Int32
			c := newPolicyClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/api/v2/responsePolicies/8" {
					t.Errorf("unexpected path %s", r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					_, _ = io.WriteString(w, `{"id":8,"type":"ResponsePolicy","name":"site","extension":9007199254740993,`+tt.original+`}`)
				case http.MethodPut:
					writes.Add(1)
					var body bam.Document
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || string(body["extension"]) != "9007199254740993" {
						t.Errorf("invalid update err=%v", err)
					}
					_ = json.NewEncoder(w).Encode(body)
				default:
					t.Errorf("unexpected request %s", r.Method)
					w.WriteHeader(http.StatusBadRequest)
				}
			})
			got, err := c.GlobalPolicies().Update(t.Context(), 8, tt.changes)
			if tt.action == "" {
				if err == nil || writes.Load() != 0 {
					t.Fatalf("invalid changes allowed %d writes err=%v", writes.Load(), err)
				}
				return
			}
			if err != nil || writes.Load() != 1 || got.Action != tt.action || got.RedirectTarget != tt.target {
				t.Fatalf("updated policy=%+v writes=%d err=%v", got, writes.Load(), err)
			}
		})
	}
}
