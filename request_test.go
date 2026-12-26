package bam_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam"
)

func testClient(t *testing.T, handler http.HandlerFunc, options ...bam.Option) *bam.Client {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/hal+json")
		handler(w, r)
	}))
	t.Cleanup(server.Close)
	client, err := bam.New(server.URL, options...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	return client
}

func TestHTTPFailuresAndMalformedSuccess(t *testing.T) {
	for _, test := range []struct {
		name, body, media string
		status            int
		apiError          bool
	}{
		{"unauthorized", `{"status":200,"code":"InvalidAuthorizationToken","message":"secret"}`, "application/json", 401, true},
		{"proxy failure", "<html>secret</html>", "text/html", 502, true},
		{"redirect", "", "text/plain", 302, true},
		{"HTML success", "<html>login</html>", "text/html", 200, false},
		{"null", "null", "application/json", 200, false},
		{"trailing value", `{} {}`, "application/json", 200, false},
		{"missing resource", `{}`, "application/json", 200, false},
		{"absent response", "", "application/json", 204, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", test.media)
				w.WriteHeader(test.status)
				_, _ = fmt.Fprint(w, test.body)
			})
			_, err := bam.NewCollection[bam.Resource](client, "configurations").Get(context.Background(), 1)
			if err == nil || strings.Contains(err.Error(), "secret") {
				t.Fatalf("error = %v", err)
			}
			var apiErr *bam.APIError
			if test.apiError {
				if !errors.As(err, &apiErr) || apiErr.StatusCode != test.status {
					t.Fatalf("expected actual HTTP status %d, got %v", test.status, err)
				}
			} else if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
				t.Fatalf("expected protocol error, got %v", err)
			}
		})
	}
}

func TestAcceptedWorkflowIsNotACompletedResource(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Location", "/api/v2/workflowRequests/42")
		w.WriteHeader(http.StatusAccepted)
		_, _ = fmt.Fprint(w, `{"id":42,"type":"WorkflowRequest","state":"PENDING"}`)
	})
	resource, err := bam.NewCollection[bam.Resource](client, "networks").Create(context.Background(), map[string]string{"type": "IPv4Network"})
	var accepted *bam.AcceptedError
	if !errors.As(err, &accepted) || resource.ID != 0 || calls.Load() != 1 {
		t.Fatalf("resource = %+v, error = %v, requests = %d", resource, err, calls.Load())
	}
	var pending bam.Resource
	if err := accepted.Resource.Decode(&pending); err != nil || pending.ID != 42 || accepted.Location != "/api/v2/workflowRequests/42" {
		t.Fatalf("pending response was lost: %+v (%v)", accepted, err)
	}
}

func TestClient_DoAcceptedWithDamagedReceipt(t *testing.T) {
	t.Parallel()
	const location = "/api/v2/workflowRequests/42?private-location"
	for _, tc := range []struct {
		name, media, body string
		truncated         bool
	}{
		{"empty", "application/json", "", false},
		{"malformed", "application/json", `{"id":7,`, false},
		{"wrong media", "text/plain", `{"id":7}`, false},
		{"non-object", "application/json", `["private-body"]`, false},
		{"null", "application/json", "null", false},
		{"too large", "application/json", `{"marker":"private-body","padding":"too large"}`, false},
		{"truncated", "application/json", `{"id":7}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.Header().Set("Location", location)
				w.Header().Set("Content-Type", tc.media)
				if tc.truncated {
					w.Header().Set("Content-Length", "100")
				}
				w.WriteHeader(http.StatusAccepted)
				_, _ = io.WriteString(w, tc.body)
			}, bam.WithResponseLimit(32))
			got, err := bam.NewCollection[bam.Resource](client, "zones").Create(t.Context(), bam.Resource{Type: "Zone"})
			accepted, ok := errors.AsType[*bam.AcceptedError](err)
			if !ok || accepted.Location != location || accepted.Resource != nil {
				t.Fatalf("lost acceptance or retained partial receipt: %v", err)
			}
			if got != (bam.Resource{}) || calls.Load() != 1 || strings.Contains(err.Error(), "private-") {
				t.Fatalf("unexpected resource, retry or unsafe message after acceptance: %v", err)
			}
			if tc.truncated {
				if !errors.Is(err, io.ErrUnexpectedEOF) {
					t.Fatalf("lost read error: %v", err)
				}
			} else if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
				t.Fatalf("lost protocol error: %v", err)
			}
		})
	}
}

func TestClient_DoRejectsReplayHeadersOnWrites(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method, key string
		values      []string
	}{
		{http.MethodPost, "Idempotency-Key", nil},
		{http.MethodPut, "X-Idempotency-Key", []string{}},
		{http.MethodPatch, "idempotency-key", []string{"private-marker"}},
		{http.MethodDelete, "X-IDEMPOTENCY-key", []string{"private-marker"}},
	} {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				w.WriteHeader(http.StatusNoContent)
			})
			header := http.Header{tc.key: tc.values}
			req := bam.Request{Method: tc.method, Path: "fixtures/1", Header: header}
			if err := client.Do(t.Context(), req, nil); err == nil || strings.Contains(err.Error(), "private-marker") {
				t.Fatalf("unexpected replay header result: %v", err)
			}
			if _, ok := header[tc.key]; !ok || calls.Load() != 0 {
				t.Fatal("request was sent or caller headers changed")
			}
		})
	}
}

func TestCollection_DeleteRejectsReplayOption(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	err := bam.NewCollection[bam.Resource](client, "fixtures").Delete(t.Context(), 7, func(h http.Header) error {
		h["Idempotency-Key"] = nil
		return nil
	})
	if err == nil || calls.Load() != 0 {
		t.Fatalf("idempotent write option reached transport: %v", err)
	}
}

func TestClient_DoRejectsMalformedPathQuery(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	})
	request := bam.Request{Method: http.MethodGet, Path: "fixtures?offset=1&filter=private-marker%zz"}
	err := client.Do(t.Context(), request, nil)
	if err == nil || calls.Load() != 0 || strings.Contains(err.Error(), "private-marker") {
		t.Fatalf("invalid request query: %v, calls=%d", err, calls.Load())
	}
}

func TestRequestCancellationAndResponseLimit(t *testing.T) {
	started := make(chan struct{})
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		_, err := bam.NewCollection[bam.Resource](client, "networks").Get(ctx, 1)
		done <- err
	}()
	<-started
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation chain lost: %v", err)
	}
	limited := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, `{"id":1,"type":"Configuration","name":"too long"}`)
	}, bam.WithResponseLimit(16))
	_, err := bam.NewCollection[bam.Resource](limited, "configurations").Get(context.Background(), 1)
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
		t.Fatalf("response limit not enforced: %v", err)
	}
}

type failingTransport struct{ err error }

func (tr failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, tr.err
}

func TestTransportErrorHidesQuery(t *testing.T) {
	t.Parallel()
	const marker = "private-filter"
	cause := errors.New("request failed for " + marker)
	client, err := bam.New("https://example.test", bam.WithHTTPClient(&http.Client{Transport: failingTransport{cause}}))
	if err != nil {
		t.Fatal(err)
	}
	views := bam.NewCollection[bam.Resource](client, "views")
	_, err = views.Page(t.Context(), bam.ListOptions{Filter: marker})
	urlErr, ok := errors.AsType[*url.Error](err)
	if !ok || !strings.Contains(urlErr.URL, marker) || !errors.Is(err, cause) {
		t.Fatalf("missing transport cause: %v", err)
	}
	if strings.Contains(err.Error(), marker) {
		t.Fatal("default error exposed the query or underlying message")
	}
}

func TestRedirectAndForeignURLsNeverReceiveCredentials(t *testing.T) {
	var foreignCalls atomic.Int32
	foreign := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { foreignCalls.Add(1) }))
	defer foreign.Close()
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Location", foreign.URL+"/api/v2/configurations")
		w.WriteHeader(http.StatusTemporaryRedirect)
	}, bam.WithBasicAuth("user", "secret"))
	for _, path := range []string{"configurations", foreign.URL + "/api/v2/configurations", "../sessions", "%2e%2e/sessions"} {
		if err := client.Do(context.Background(), bam.Request{Method: http.MethodGet, Path: path}, nil); err == nil {
			t.Fatalf("expected rejection for %q", path)
		}
	}
	if foreignCalls.Load() != 0 {
		t.Fatal("credentials could reach foreign origin")
	}
}

func TestRequestHeadersAndQueryAreOwnedCopies(t *testing.T) {
	headers := http.Header{"authorization": {"Bearer attacker"}, "cookie": {"session=old"}, "X-Bcn-Test": {"true"}}
	originalHeaders := headers.Clone() // Deliberately include noncanonical caller keys.
	query := url.Values{"fields": {"id,type"}}
	transportClient := &http.Client{Timeout: time.Minute}
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		user, token, ok := r.BasicAuth()
		if !ok || user != "user" || token != "api-token" || r.Header.Get("Cookie") != "" || r.Header.Get("X-Bcn-Test") != "true" {
			t.Errorf("incorrect authentication or request headers")
		}
		if r.Header.Get("Content-Type") != "application/merge-patch+json" || r.Header.Get("Accept") != "application/hal+json" || r.URL.Query().Get("fields") != "id,type" {
			t.Error("incorrect JSON contract")
		}
		w.WriteHeader(http.StatusNoContent)
	}, bam.WithHTTPClient(transportClient), bam.WithBasicAuth("user", "api-token"))
	err := client.Do(context.Background(), bam.Request{Method: http.MethodPatch, Path: "sessions/current", Header: headers, Query: query, Body: map[string]string{"state": "LOGGED_OUT"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(headers, originalHeaders) || query.Get("fields") != "id,type" || transportClient.Timeout != time.Minute || transportClient.CheckRedirect != nil {
		t.Fatal("caller-owned settings were modified")
	}
}

func TestCollectionUpdateRequiresCompleteJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, body string
		status     int
	}{
		{"partial content", `{"id":7,"type":"Zone"}`, http.StatusPartialContent},
		{"invalid UTF-8", `{"id":7,"type":"Zone","name":"` + "\xff" + `"}`, http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var edits, writes atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("ETag", `"v1"`)
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
					return
				}
				writes.Add(1)
				_, _ = io.WriteString(w, `{"id":7,"type":"Zone"}`)
			})
			items := bam.NewCollection[bam.Resource](client, "zones")
			doc, tag, err := items.DocumentWithETag(t.Context(), 7)
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || doc != nil || tag != "" {
				t.Errorf("versioned read accepted an invalid representation: %v", err)
			}
			_, err = items.Update(t.Context(), 7, func(doc bam.Document) error {
				edits.Add(1)
				return doc.Set("name", "updated")
			})
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || edits.Load() != 0 || writes.Load() != 0 {
				t.Fatalf("update err=%v edits=%d writes=%d", err, edits.Load(), writes.Load())
			}
		})
	}
}
