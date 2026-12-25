package bam_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
)

func TestFullReplacementPreservesUnknownFields(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v2/configurations/17" || r.URL.RawQuery != "" {
			t.Error("full document used a projection or an incorrect resource path")
		}
		if r.Method == http.MethodGet {
			_, _ = fmt.Fprint(w, `{"id":17,"type":"Configuration","name":"old","future":{"number":9007199254740993,"enabled":false,"nullable":null},"_links":{"self":{"href":"/api/v2/configurations/17"}}}`)
			return
		}
		var body bam.Document
		if r.Method != http.MethodPut || json.NewDecoder(r.Body).Decode(&body) != nil {
			t.Error("invalid replacement")
		}
		if string(body["future"]) != `{"number":9007199254740993,"enabled":false,"nullable":null}` || string(body["name"]) != `"new"` {
			t.Errorf("unknown fields or edit were lost: %s", body["future"])
		}
		if _, present := body["_links"]; present {
			t.Error("HAL metadata was sent in a replacement")
		}
		if err := json.NewEncoder(w).Encode(body); err != nil {
			t.Error(err)
		}
	})
	collection := bam.NewCollection[bam.Resource](client, "configurations")
	document, err := collection.Document(context.Background(), 17)
	if err != nil {
		t.Fatal(err)
	}
	updated := document.Clone()
	if err := updated.Set("name", "new"); err != nil {
		t.Fatal(err)
	}
	result, err := collection.Replace(context.Background(), 17, updated)
	if err != nil || result.Name != "new" {
		t.Fatalf("Replace = %+v, %v", result, err)
	}
	if string(document["name"]) != `"old"` || updated["_links"] == nil {
		t.Fatal("replacement mutated caller-owned data")
	}
	updated["future"][0] = '['
	if document["future"][0] != '{' {
		t.Fatal("Clone shares raw JSON storage")
	}
}

func TestReplaceRejectsWrongResponseType(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodPut {
			t.Errorf("method = %s", r.Method)
		}
		_, _ = fmt.Fprint(w, `{"id":17,"type":"Zone"}`)
	})
	collection := bam.NewCollection[bam.Resource](client, "configurations")
	_, err := collection.Replace(t.Context(), 17, bam.Document{"id": json.RawMessage(`17`), "type": json.RawMessage(`"Configuration"`)})
	var protocol *bam.ProtocolError
	if !errors.As(err, &protocol) || calls.Load() != 1 {
		t.Fatalf("Replace = %v after %d requests", err, calls.Load())
	}
}

func TestInvalidResourceOperationsNeverSendRequests(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) { calls.Add(1) })
	collection := bam.NewCollection[bam.Resource](client, "configurations")
	ctx := context.Background()
	for _, document := range []bam.Document{
		nil,
		{"name": json.RawMessage(`"partial"`)},
		{"id": json.RawMessage(`2`), "type": json.RawMessage(`"Configuration"`)},
		{"id": json.RawMessage(`1`)},
	} {
		if _, err := collection.Replace(ctx, 1, document); err == nil {
			t.Error("incomplete or mismatching replacement accepted")
		}
	}
	if _, err := collection.Get(ctx, 0); err == nil {
		t.Error("zero resource ID accepted")
	}
	if _, err := bam.ChildCollection[bam.Resource](client, "zones", -1, "resourceRecords").Create(ctx, map[string]string{"type": "HostRecord"}); err == nil {
		t.Error("negative scope accepted")
	}
	if _, err := bam.NewCollection[bam.Resource](client, "../sessions").Page(ctx, bam.ListOptions{}); err == nil {
		t.Error("invalid collection name accepted")
	}
	if calls.Load() != 0 {
		t.Fatal("invalid operation reached server")
	}
}

func TestResourceIdentityMustMatchRequestedID(t *testing.T) {
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":2,"type":"Configuration"}`)
	})
	collection := bam.NewCollection[bam.Resource](client, "configurations")
	if _, err := collection.Get(context.Background(), 1); err == nil {
		t.Fatal("different resource returned as requested resource")
	}
	if _, err := collection.Document(context.Background(), 1); err == nil {
		t.Fatal("different document returned as requested document")
	}
}

func TestCollection_GetDiscardsPartialResource(t *testing.T) {
	t.Parallel()
	type fixture struct {
		ID    int64 `json:"id"`
		Count int   `json:"count"`
	}
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":7,"type":"Fixture","count":"invalid"}`)
	})
	got, err := bam.NewCollection[fixture](client, "fixtures").Get(t.Context(), 7)
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || got != (fixture{}) {
		t.Fatalf("partial result on decode failure: %+v, %v", got, err)
	}
}

func TestReplaceRejectsRedactedDocuments(t *testing.T) {
	for _, redacted := range []string{`["secret"]`, `"secret"`, `{}`, `[1]`, `invalid`} {
		t.Run(redacted, func(t *testing.T) {
			var calls atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = fmt.Fprint(w, `{"id":7,"type":"Fixture"}`)
			})
			document := bam.Document{
				"id": json.RawMessage(`7`), "type": json.RawMessage(`"Fixture"`),
				"_redactedFields": json.RawMessage(redacted),
			}
			if _, err := bam.NewCollection[bam.Resource](client, "fixtures").Replace(context.Background(), 7, document); err == nil {
				t.Error("redacted replacement succeeded")
			}
			if calls.Load() != 0 {
				t.Fatal("redacted replacement reached the server")
			}
		})
	}
}

func TestReplaceAcceptsDocumentsWithoutRedaction(t *testing.T) {
	for _, redacted := range []string{"", `[]`, `null`} {
		t.Run(redacted, func(t *testing.T) {
			var calls atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				_, _ = fmt.Fprint(w, `{"id":7,"type":"Fixture"}`)
			})
			document := bam.Document{"id": json.RawMessage(`7`), "type": json.RawMessage(`"Fixture"`)}
			if redacted != "" {
				document["_redactedFields"] = json.RawMessage(redacted)
			}
			if _, err := bam.NewCollection[bam.Resource](client, "fixtures").Replace(context.Background(), 7, document); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 {
				t.Fatal("complete replacement was not sent exactly once")
			}
		})
	}
}

func TestItemTypesGuardBeforeDecodeAndDelete(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	c := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Method != http.MethodGet {
			t.Errorf("unexpected write %s", r.Method)
		}
		_, _ = fmt.Fprint(w, `{"id":17,"type":"Other","name":"outside"}`)
	})
	kinds := []string{"Configuration"}
	type projection struct {
		ID int64 `json:"id"`
	}
	items := bam.NewCollection[projection](c, "configurations").WithItemTypes(kinds...)
	kinds[0] = "Other"
	got, err := items.Get(t.Context(), 17)
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || got.ID != 0 {
		t.Fatalf("wrong projected item %+v: %v", got, err)
	}
	if _, err := items.Create(t.Context(), bam.Resource{Type: "Other"}); err == nil {
		t.Error("unexpected type allowed for create")
	}
	if err := items.Delete(t.Context(), 17); err == nil || calls.Load() != 2 {
		t.Fatalf("unsafe delete %v (%d requests)", err, calls.Load())
	}
}
