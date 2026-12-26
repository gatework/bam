package deployment_test

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gatework/bam"
	"github.com/gatework/bam/deployment"
)

func TestSubmissionServicePresence(t *testing.T) {
	t.Parallel()
	for _, service := range []string{`null`, `""`, `"DHCPv4"`, `false`} {
		t.Run(service, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = io.WriteString(w, `{"id":12,"type":"FullDeployment","service":`+service+`}`)
			}))
			t.Cleanup(server.Close)
			got, err := newClient(t, server).ForServer(9).Full(t.Context(), deployment.DNS)
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || got != (deployment.Task{}) || calls.Load() != 1 {
				t.Fatalf("receipt = %+v, err=%v calls=%d", got, err, calls.Load())
			}
		})
	}
}

func TestWaitRejectsContradictoryIdentity(t *testing.T) {
	t.Parallel()
	for name, last := range map[string]string{
		"kind":    `{"id":7,"type":"ValidationDeployment","state":"COMPLETED"}`,
		"service": `{"id":7,"type":"FullDeployment","service":"DHCPv4","state":"COMPLETED"}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch calls.Add(1) {
				case 1:
					_, _ = io.WriteString(w, `{"id":7,"type":"FullDeployment","state":"QUEUED","service":"DNS"}`)
				case 2:
					_, _ = io.WriteString(w, `{"id":7,"type":"FullDeployment","state":"RUNNING"}`)
				default:
					_, _ = io.WriteString(w, last)
				}
			}))
			t.Cleanup(server.Close)
			got, err := newClient(t, server).Tasks().Wait(t.Context(), 7, deployment.WaitOptions{Interval: time.Millisecond})
			if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || got.State != deployment.StateRunning || calls.Load() != 3 {
				t.Fatalf("last = %+v, err=%v calls=%d", got, err, calls.Load())
			}
		})
	}
}

func TestOutcomeDistinguishesFailureFromUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state   deployment.State
		done    bool
		failed  bool
		unknown bool
	}{
		{deployment.StatePending, false, false, false},
		{deployment.StateCancelling, false, false, false},
		{deployment.StateCompletedWithWarnings, true, false, false},
		{deployment.StateCancelled, true, true, false},
		{deployment.StateFailed, true, true, false},
		{deployment.StateUnknown, false, false, true},
	} {
		done, err := (deployment.Task{ID: 1, State: tc.state}).Outcome()
		_, failed := errors.AsType[*deployment.FailureError](err)
		_, unknown := errors.AsType[*deployment.StateError](err)
		if done != tc.done || failed != tc.failed || unknown != tc.unknown {
			t.Fatalf("%s: done=%t, err=%v", tc.state, done, err)
		}
	}
}

func TestWaitRejectsPartialCompletion(t *testing.T) {
	t.Parallel()
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if calls.Add(1) == 1 {
			_, _ = io.WriteString(w, `{"id":7,"type":"FullDeployment","state":"RUNNING","service":"DNS"}`)
			return
		}
		w.WriteHeader(http.StatusPartialContent)
		_, _ = io.WriteString(w, `{"id":7,"type":"FullDeployment","state":"COMPLETED"}`)
	}))
	t.Cleanup(server.Close)
	task, err := newClient(t, server).Tasks().Wait(t.Context(), 7, deployment.WaitOptions{Interval: time.Millisecond})
	if _, ok := errors.AsType[*bam.ProtocolError](err); !ok || task.State != deployment.StateRunning || calls.Load() != 2 {
		t.Fatalf("last task=%v err=%v calls=%d", task, err, calls.Load())
	}
}
