package configuration_test

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/gatework/bam"
	"github.com/gatework/bam/configuration"
)

func TestClientCreatesConfiguration(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/api/v2/configurations" {
			t.Errorf("request = %s %s, want POST /api/v2/configurations", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		var body map[string]string
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if body["type"] != "Configuration" || body["name"] != "Warehouse" ||
			body["description"] != "Inventory" || body["configurationGroup"] != "West Coast" {
			t.Errorf("unexpected create body: %#v", body)
		}
		w.Header().Set("Content-Type", "application/hal+json")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"id":11,"type":"Configuration","name":"Warehouse","description":null,"configurationGroup":"West Coast"}`))
	}))
	t.Cleanup(server.Close)
	client, err := bam.New(server.URL, bam.WithHTTPClient(server.Client()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)

	got, err := configuration.New(client).Configurations().Create(context.Background(), configuration.Spec{
		Name:               "Warehouse",
		Description:        "Inventory",
		ConfigurationGroup: "West Coast",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.ID != 11 || got.Type != "Configuration" || got.Name != "Warehouse" || got.Description != nil ||
		got.ConfigurationGroup == nil || *got.ConfigurationGroup != "West Coast" {
		t.Fatalf("unexpected configuration: %+v", got)
	}
}

func TestSpecRequiresName(t *testing.T) {
	t.Parallel()
	if _, err := json.Marshal(configuration.Spec{}); err == nil {
		t.Fatal("expected an error for a configuration without a name")
	}
}

func TestConfigurationUpdateAndCheckedDelete(t *testing.T) {
	t.Parallel()
	const original = `{"id":8,"type":"Configuration","description":"before","future":{"serial":9007199254740993},"_links":{"self":{"href":"/api/v2/configurations/8"}}}`
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx := calls.Add(1)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path != "/api/v2/configurations/8" {
			t.Errorf("path: %s", r.URL.Path)
		}
		switch idx {
		case 1, 3:
			if r.Method != http.MethodGet {
				t.Error("missing preflight")
			}
			_, _ = io.WriteString(w, original)
		case 2:
			var d bam.Document
			if err := json.NewDecoder(r.Body).Decode(&d); err != nil {
				t.Error(err)
			}
			if r.Method != http.MethodPut || d["_links"] != nil || string(d["description"]) != `""` || string(d["future"]) != `{"serial":9007199254740993}` {
				t.Error("destructive replacement")
			}
			_ = json.NewEncoder(w).Encode(d)
		case 4:
			if r.Method != http.MethodDelete {
				t.Error("expected delete")
			}
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Error("unexpected request")
		}
	}))
	t.Cleanup(server.Close)
	c, err := bam.New(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	items := configuration.New(c).Configurations()
	got, err := items.Update(t.Context(), 8, configuration.Changes{Description: bam.Set("")})
	if err != nil || got.Description == nil || *got.Description != "" {
		t.Fatalf("update: %+v %v", got, err)
	}
	if err := items.Delete(t.Context(), 8); err != nil || calls.Load() != 4 {
		t.Fatalf("delete: %v calls %d", err, calls.Load())
	}
}
