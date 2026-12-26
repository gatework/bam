package bam_test

import (
	"context"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/gatework/bam"
)

func TestUninitializedClient(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		client *bam.Client
	}{
		{"zero", &bam.Client{}},
		{"nil", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := tc.client
			ctx, cancel := context.WithTimeout(t.Context(), time.Second)
			defer cancel()
			ctx = client.BindSession(ctx)
			if _, err := client.Login(ctx, "username", "fixture"); !errors.Is(err, bam.ErrUninitializedClient) {
				t.Fatalf("login: %v", err)
			}
			if err := client.Logout(ctx); !errors.Is(err, bam.ErrUninitializedClient) {
				t.Fatalf("logout: %v", err)
			}
			if err := client.Do(ctx, bam.Request{Method: http.MethodGet, Path: "views"}, nil); !errors.Is(err, bam.ErrUninitializedClient) {
				t.Fatalf("request: %v", err)
			}
			collection := bam.NewCollection[bam.Resource](client, "views")
			if _, err := collection.Get(ctx, 1); !errors.Is(err, bam.ErrUninitializedClient) {
				t.Fatalf("collection: %v", err)
			}
			var count int
			for _, err := range collection.All(ctx, bam.ListOptions{}) {
				count++
				if !errors.Is(err, bam.ErrUninitializedClient) {
					t.Fatalf("pagination: %v", err)
				}
			}
			if count != 1 {
				t.Fatalf("pagination returned %d values", count)
			}
			client.CloseIdleConnections()
		})
	}
}

type borrowedTransport struct {
	http.RoundTripper
	closes int
}

func (t *borrowedTransport) CloseIdleConnections() { t.closes++ }

func TestWithHTTPClient_BorrowedTransport(t *testing.T) {
	t.Parallel()
	transport := &borrowedTransport{RoundTripper: http.DefaultTransport}
	supplied := &http.Client{Transport: transport}
	client, err := bam.New("https://example.test", bam.WithHTTPClient(supplied))
	if err != nil {
		t.Fatal(err)
	}
	client.CloseIdleConnections()
	if supplied.Transport != transport || transport.closes != 0 {
		t.Fatal("client modified a borrowed transport")
	}
}
