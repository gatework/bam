package bam_test

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
)

func TestCollection_DocumentWithETag(t *testing.T) {
	t.Parallel()
	const body = `{"id":7,"type":"Zone","future":9007199254740993}`
	for _, tt := range []struct {
		name  string
		tags  []string
		valid bool
	}{
		{"strong", []string{`"one,two"`}, true},
		{"empty opaque value", []string{`""`}, true},
		{"missing", nil, false},
		{"repeated", []string{`"same"`, `"same"`}, false},
		{"weak", []string{`W/"weak"`}, false},
		{"multiple", []string{`"one", "two"`}, false},
		{"wildcard", []string{"*"}, false},
		{"unquoted", []string{"plain"}, false},
		{"space", []string{`"white space"`}, false},
		{"overlong", []string{`"` + strings.Repeat("a", 255) + `"`}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var reads atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/zones/7" {
					t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
				}
				reads.Add(1)
				for _, tag := range tt.tags {
					w.Header().Add("ETag", tag)
				}
				_, _ = io.WriteString(w, body)
			})
			zones := bam.NewCollection[bam.Document](client, "zones").WithItemTypes("Zone")
			doc, tag, err := zones.DocumentWithETag(t.Context(), 7)
			if tt.valid {
				if err != nil || tag != tt.tags[0] || string(doc["future"]) != "9007199254740993" {
					t.Fatalf("document=%s, tag=%q, err=%v", doc, tag, err)
				}
			} else if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || tag != "" || doc != nil {
				t.Fatalf("unexpected versioned result: doc=%s, tag=%q, err=%v", doc, tag, err)
			}
			if reads.Load() != 1 {
				t.Fatalf("reads = %d", reads.Load())
			}
			if _, err := zones.Document(t.Context(), 7); err != nil {
				t.Errorf("ordinary read: %v", err)
			}
		})
	}
}

func TestCollection_DocumentWithETag_ValidatesIdentity(t *testing.T) {
	t.Parallel()
	client := testClient(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("ETag", `"expected"`)
		_, _ = io.WriteString(w, `{"id":8,"type":"Zone"}`)
	})
	doc, tag, err := bam.NewCollection[bam.Document](client, "zones").DocumentWithETag(t.Context(), 7)
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || doc != nil || tag != "" {
		t.Fatalf("invalid resource supplied doc=%v tag=%q err=%v", doc, tag, err)
	}
}

func TestWithIfMatch(t *testing.T) {
	t.Parallel()
	var writes atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			if r.Header.Get("If-Match") != "" {
				t.Error("write condition leaked to read")
			}
			w.Header().Set("ETag", `"first"`)
			_, _ = io.WriteString(w, `{"type":"Zone","id":7,"future":9007199254740993}`)
			return
		}
		writes.Add(1)
		if r.Method != http.MethodPut || r.Header.Get("If-Match") != `"first"` || r.Header.Get("X-BCN-Change-Control-Comment") != "review" {
			t.Error("missing write precondition or change comment")
		}
		var doc bam.Document
		if json.NewDecoder(r.Body).Decode(&doc) != nil || string(doc["future"]) != "9007199254740993" {
			t.Error("write lost an unknown field")
		}
		w.WriteHeader(http.StatusPreconditionFailed)
	})
	zones := bam.NewCollection[bam.Document](client, "zones")
	doc, tag, err := zones.DocumentWithETag(t.Context(), 7)
	if err != nil {
		t.Fatal(err)
	}
	_, err = zones.Replace(t.Context(), 7, doc, bam.WithIfMatch(tag), bam.WithChangeControlComment("review"))
	if api, ok := errors.AsType[*bam.APIError](err); !ok || api.StatusCode != http.StatusPreconditionFailed || writes.Load() != 1 {
		t.Fatalf("writes=%d err=%v", writes.Load(), err)
	}
}

func TestWithIfMatch_RejectInvalid(t *testing.T) {
	t.Parallel()
	client := testClient(t, func(http.ResponseWriter, *http.Request) { t.Error("invalid condition reached a server") })
	zones := bam.NewCollection[bam.Document](client, "zones")
	for _, tag := range []string{"", "*", `W/"weak"`, `"one","two"`, "\"bad\n\""} {
		if err := zones.Delete(t.Context(), 7, bam.WithIfMatch(tag)); err == nil {
			t.Errorf("allowed invalid tag %q", tag)
		}
	}
	if err := zones.Delete(t.Context(), 7, bam.WithIfMatch(`"one"`), bam.WithIfMatch(`"two"`)); err == nil {
		t.Error("allowed duplicate condition")
	}
}

func FuzzIsStrongETag(f *testing.F) {
	for _, seed := range []string{`"ok"`, "*", `W/"weak"`, `"a","b"`, "\r\n", ""} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, tag string) {
		h := make(http.Header)
		err := bam.WithIfMatch(tag)(h)
		if !bam.IsStrongETag(tag) {
			if err == nil || len(h) != 0 {
				t.Fatal("invalid tag set a header")
			}
			return
		}
		if err != nil || h.Get("If-Match") != tag || len(tag) > 256 || strings.Count(tag, `"`) != 2 || strings.ContainsAny(tag, "\r\n") {
			t.Fatalf("invalid If-Match header: %q", tag)
		}
	})
}
