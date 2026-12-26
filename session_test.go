package bam_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam"
)

func TestSessionsAreIsolatedAndDoNotUseCookies(t *testing.T) {
	var cookieSeen atomic.Bool
	handler := func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Cookie") != "" {
			cookieSeen.Store(true)
		}
		switch r.URL.Path {
		case "/api/v2/sessions":
			if r.Header.Get("Authorization") != "" {
				t.Error("login used preexisting credentials")
			}
			var body struct{ Username, Password string }
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Password != "password" {
				t.Error("invalid login payload")
			}
			http.SetCookie(w, &http.Cookie{Name: "legacy", Value: "must-not-be-replayed"})
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"id":1,"type":"UserSession","basicAuthenticationCredentials":%q,"apiTokenExpirationDateTime":"2026-11-08T00:00:00Z"}`, base64.StdEncoding.EncodeToString([]byte(body.Username+":api-token")))
		case "/api/v2/sessions/current":
			var patch struct{ State string }
			if r.Method != http.MethodPatch || r.Header.Get("Content-Type") != "application/merge-patch+json" || json.NewDecoder(r.Body).Decode(&patch) != nil || patch.State != "LOGGED_OUT" {
				t.Error("logout did not use the v2 session transition")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			user, token, ok := r.BasicAuth()
			if !ok || token != "api-token" || user != r.URL.Query().Get("expectedUser") {
				t.Error("request used another client's session")
			}
			_, _ = fmt.Fprint(w, `{"id":1,"type":"Configuration"}`)
		}
	}
	clients := []*bam.Client{testClient(t, handler), testClient(t, handler)}
	var wg sync.WaitGroup
	for i, client := range clients {
		wg.Go(func() {
			username := fmt.Sprintf("user%d", i)
			session, err := client.Login(context.Background(), username, "password")
			if err != nil || session.ID != 1 || session.ExpiresAt.IsZero() {
				t.Errorf("Login = %+v, %v", session, err)
				return
			}
			if strings.Contains(fmt.Sprint(session), "api-token") {
				t.Error("session metadata exposes token")
			}
			if _, err := client.Login(context.Background(), username, "password"); err == nil {
				t.Error("repeated Login silently abandoned the old session")
			}
			var reads sync.WaitGroup
			for range 12 {
				reads.Go(func() {
					var result bam.Resource
					err := client.Do(context.Background(), bam.Request{Method: http.MethodGet, Path: "configurations/1?expectedUser=" + username}, &result)
					if err != nil {
						t.Error(err)
					}
				})
			}
			reads.Wait()
			if err := client.Logout(context.Background()); err != nil {
				t.Error(err)
			}
			if err := client.Logout(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if cookieSeen.Load() {
		t.Fatal("legacy cookies escaped the transport")
	}
}

func TestFailedLoginDoesNotInstallCredentials(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("malformed login installed credentials")
		}
		calls.Add(1)
		_, _ = fmt.Fprint(w, `{"id":1,"type":"UserSession","basicAuthenticationCredentials":"not-base64"}`)
	})
	for range 2 {
		if _, err := client.Login(context.Background(), "user", "secret"); err == nil || strings.Contains(err.Error(), "secret") {
			t.Fatalf("invalid login result: %v", err)
		}
	}
	if calls.Load() != 2 {
		t.Fatal("failed login prevented a later attempt")
	}
}

func TestClient_LoginRejectsWrappedCredentials(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, delimiter string }{
		{"carriage return", "\r"},
		{"line feed", "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := base64.StdEncoding.EncodeToString([]byte("test:fixture"))
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("Authorization") != "" {
					t.Error("malformed credentials installed")
				}
				if r.Method == http.MethodPost {
					_, _ = fmt.Fprintf(w, `{"id":1,"type":"UserSession","basicAuthenticationCredentials":%q}`,
						token[:4]+tc.delimiter+token[4:])
					return
				}
				w.WriteHeader(http.StatusNoContent)
			})
			_, err := client.Login(t.Context(), "test", "fixture")
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok {
				t.Fatalf("login accepted invalid credential bytes: %v", err)
			}
			if err := client.Do(t.Context(), bam.Request{Method: http.MethodGet, Path: "fixtures"}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestCollection_UpdateRejectsSessionReplacement(t *testing.T) {
	t.Parallel()
	var reads, writes atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method {
		case http.MethodPatch:
			w.WriteHeader(http.StatusNoContent)
			return
		case http.MethodPost:
			_, _ = fmt.Fprintf(w, `{"id":2,"type":"UserSession","basicAuthenticationCredentials":%q}`,
				base64.StdEncoding.EncodeToString([]byte("test:fixture")))
			return
		case http.MethodGet:
			reads.Add(1)
		default:
			writes.Add(1)
		}
		_, _ = fmt.Fprint(w, `{"id":1,"type":"Fixture"}`)
	}, bam.WithBasicAuth("test", "fixture"))
	ctx := t.Context()
	items := bam.NewCollection[bam.Resource](client, "fixtures")
	_, err := items.Update(ctx, 1, func(d bam.Document) error {
		if err := client.Logout(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := client.Login(ctx, "test", "fixture"); err != nil {
			t.Fatal(err)
		}
		return d.Set("name", "edited")
	})
	if !errors.Is(err, bam.ErrSessionChanged) || reads.Load() != 1 || writes.Load() != 0 {
		t.Fatalf("session replacement during update: err=%v reads=%d writes=%d", err, reads.Load(), writes.Load())
	}
}

func TestCollection_AllRejectsSessionChangesBetweenPages(t *testing.T) {
	t.Parallel()
	var reads atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPatch {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		if reads.Add(1) == 1 {
			_, _ = fmt.Fprint(w, `{"count":1,"data":[{"id":1}],"_links":{"next":{"href":"?offset=1"}}}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"count":0,"data":[]}`)
	}, bam.WithBasicAuth("test", "fixture"))
	ctx := t.Context()
	items := bam.NewCollection[bam.Resource](client, "fixtures")
	all := items.All(ctx, bam.ListOptions{})
	var terminal error
	for _, err := range all {
		if err != nil {
			terminal = err
			break
		}
		if err := client.Logout(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if !errors.Is(terminal, bam.ErrSessionChanged) || reads.Load() != 1 {
		t.Fatalf("session change did not stop pagination: %v, reads=%d", terminal, reads.Load())
	}
	for _, err := range all {
		t.Fatalf("repeated iterator did not start a fresh query: %v", err)
	}
	if reads.Load() != 2 {
		t.Fatalf("repeated iteration reads=%d", reads.Load())
	}
}

func TestClient_BindSession(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	handler := func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}
	first := testClient(t, handler, bam.WithBearerToken("fixture"))
	second := testClient(t, handler, bam.WithBearerToken("fixture"))
	ctx := t.Context()
	bound := second.BindSession(first.BindSession(ctx))
	if err := first.Logout(ctx); err != nil {
		t.Fatal(err)
	}
	items := bam.NewCollection[bam.Resource](first, "fixtures")
	stale := items.BindSession(bound)
	if err := items.Delete(stale, 1); !errors.Is(err, bam.ErrSessionChanged) {
		t.Fatalf("rebinding refreshed session: %v", err)
	}
	if err := first.Logout(stale); !errors.Is(err, bam.ErrSessionChanged) {
		t.Fatalf("stale logout: %v", err)
	}
	if _, err := first.Login(stale, "test", "fixture"); !errors.Is(err, bam.ErrSessionChanged) {
		t.Fatalf("stale login: %v", err)
	}
	if err := second.Do(bound, bam.Request{Method: http.MethodGet, Path: "fixtures"}, nil); err != nil {
		t.Fatalf("another client's session change affected a bound request: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("stale binding allowed a request: calls=%d", calls.Load())
	}
}

func TestClient_BindSessionLogoutResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		stale  bool
	}{
		{"unauthorized", http.StatusUnauthorized, true},
		{"unavailable", http.StatusServiceUnavailable, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodPatch {
					w.WriteHeader(tc.status)
					return
				}
				if r.Header.Get("Authorization") == "" {
					t.Error("missing credentials on retained binding")
				}
				w.WriteHeader(http.StatusNoContent)
			}, bam.WithBearerToken("fixture"))
			ctx := client.BindSession(t.Context())
			if err := client.Logout(ctx); err == nil {
				t.Fatal("expected logout failure")
			}
			err := client.Do(ctx, bam.Request{Method: http.MethodGet, Path: "fixtures"}, nil)
			if tc.stale && !errors.Is(err, bam.ErrSessionChanged) || !tc.stale && err != nil {
				t.Fatalf("session availability after failed logout: %v", err)
			}
		})
	}
}

func TestCollection_DeleteBindsBeforeWriteOptions(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}, bam.WithBearerToken("fixture"))
	items := bam.NewCollection[bam.Resource](client, "fixtures")
	ctx := t.Context()
	err := items.Delete(ctx, 1, func(_ http.Header) error {
		return client.Logout(ctx)
	})
	if !errors.Is(err, bam.ErrSessionChanged) || calls.Load() != 1 {
		t.Fatalf("delete switched sessions: %v, calls=%d", err, calls.Load())
	}
}

type marshalBody func() ([]byte, error)

func (f marshalBody) MarshalJSON() ([]byte, error) { return f() }

func TestClient_DoBindsBeforeEncoding(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}, bam.WithBearerToken("fixture"))
	ctx := t.Context()
	body := marshalBody(func() ([]byte, error) {
		return []byte(`{"name":"edited"}`), client.Logout(ctx)
	})
	err := client.Do(ctx, bam.Request{Method: http.MethodPost, Path: "fixtures", Body: body}, nil)
	if !errors.Is(err, bam.ErrSessionChanged) || calls.Load() != 1 {
		t.Fatalf("request switched sessions: %v, calls=%d", err, calls.Load())
	}
}

func TestLogoutRetainsCredentialsUntilServerAccepts(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := r.BasicAuth(); !ok {
			t.Error("retry lost session credentials")
		}
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = fmt.Fprint(w, `{"code":"Unavailable"}`)
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"code":"InvalidAuthorizationToken"}`)
	}, bam.WithBasicAuth("user", "token"))
	if err := client.Logout(context.Background()); err == nil {
		t.Fatal("unavailable server was reported as a successful logout")
	}
	if err := client.Logout(context.Background()); err == nil {
		t.Fatal("401 must remain inspectable")
	}
	if err := client.Logout(context.Background()); err != nil || calls.Load() != 2 {
		t.Fatal("expired credentials were not cleared")
	}
}

func TestTruncatedUnauthorizedResponseStillClearsCredentials(t *testing.T) {
	var calls atomic.Int32
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Content-Length", "100")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"code":`)
	}, bam.WithBasicAuth("user", "token"))
	err := client.Logout(context.Background())
	var apiErr *bam.APIError
	if !errors.As(err, &apiErr) || apiErr.StatusCode != http.StatusUnauthorized || !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Fatalf("HTTP status or read failure lost: %v", err)
	}
	if err := client.Logout(context.Background()); err != nil || calls.Load() != 1 {
		t.Fatal("401 did not clear expired credentials")
	}
}

func TestQueuedSessionOperationCanBeCanceled(t *testing.T) {
	started := make(chan struct{})
	client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
		if _, err := io.Copy(io.Discard, r.Body); err != nil {
			t.Error(err)
		}
		close(started)
		<-r.Context().Done()
	})
	loginContext, stopLogin := context.WithCancel(context.Background())
	defer stopLogin()
	loginDone := make(chan error, 1)
	go func() {
		_, err := client.Login(loginContext, "user", "password")
		loginDone <- err
	}()
	<-started
	logoutContext, cancelLogout := context.WithCancel(context.Background())
	logoutDone := make(chan error, 1)
	go func() { logoutDone <- client.Logout(logoutContext) }()
	cancelLogout()
	select {
	case err := <-logoutDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("queued logout returned %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("canceled logout waited for the active login")
	}
	stopLogin()
	if err := <-loginDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("active login cancellation returned %v", err)
	}
}

func TestPartialSessionResponsePreservesCredentials(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"login", "logout"} {
		t.Run(action, func(t *testing.T) {
			t.Parallel()
			var options []bam.Option
			if action == "logout" {
				options = append(options, bam.WithBasicAuth("fixture", "original"))
			}
			var mutations atomic.Int32
			client := testClient(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					user, token, ok := r.BasicAuth()
					if action == "login" && ok || action == "logout" && (!ok || user != "fixture" || token != "original") {
						t.Error("partial response changed client credentials")
					}
					w.WriteHeader(http.StatusNoContent)
					return
				}
				mutations.Add(1)
				w.WriteHeader(http.StatusPartialContent)
				_, _ = fmt.Fprintf(w, `{"id":1,"type":"UserSession","basicAuthenticationCredentials":%q}`,
					base64.StdEncoding.EncodeToString([]byte("fixture:replacement")))
			}, options...)
			ctx := client.BindSession(t.Context())
			var err error
			if action == "login" {
				_, err = client.Login(ctx, "fixture", "password")
			} else {
				err = client.Logout(ctx)
			}
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || mutations.Load() != 1 {
				t.Fatalf("unexpected session result: err=%v requests=%d", err, mutations.Load())
			}
			if err := client.Do(ctx, bam.Request{Method: http.MethodGet, Path: "fixtures"}, nil); err != nil {
				t.Fatal(err)
			}
		})
	}
}
