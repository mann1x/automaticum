package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mann1x/automaticum/internal/daemon"
)

// holdDaemon answers a run's and an endpoint's state, changed by the test.
type holdDaemon struct {
	mu   sync.Mutex
	runs map[string]daemon.RunView
	ep   daemon.EndpointControl
}

func (h *holdDaemon) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case strings.HasPrefix(r.URL.Path, "/v1/runs/"):
		json.NewEncoder(w).Encode(h.runs[strings.TrimPrefix(r.URL.Path, "/v1/runs/")])
	case r.URL.Path == "/v1/endpoints/e":
		json.NewEncoder(w).Encode(h.ep)
	default:
		http.NotFound(w, r)
	}
}

func (h *holdDaemon) set(f func(*holdDaemon)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	f(h)
}

func TestWaitHeld(t *testing.T) {
	holdPoll = 10 * time.Millisecond
	h := &holdDaemon{runs: map[string]daemon.RunView{"r1": {ID: "r1", State: "running", Pausing: true}, "r2": {ID: "r2", State: "running"}}}
	srv := httptest.NewServer(h)
	defer srv.Close()
	c := &client{base: srv.URL}
	ctx := context.Background()
	// Held after a while: exit 0.
	go func() {
		time.Sleep(50 * time.Millisecond)
		h.set(func(h *holdDaemon) {
			now := time.Now()
			h.runs["r1"] = daemon.RunView{ID: "r1", State: "running", Held: true, HeldSince: &now}
			h.runs["r2"] = daemon.RunView{ID: "r2", State: "finished", Verdict: "PASS"}
		})
	}()
	if err := waitHeld(ctx, c, []string{"r1", "r2"}, time.Second, false); err != nil {
		t.Fatalf("held: %v", err)
	}
	// A run that must hold and ends first: exit 5; one never held: exit 4.
	if err := waitHeld(ctx, c, []string{"r2"}, time.Second, true); !errors.Is(err, exitCode(waitOver)) {
		t.Errorf("ended first: %v", err)
	}
	h.set(func(h *holdDaemon) { h.runs["r3"] = daemon.RunView{ID: "r3", State: "running", Pausing: true} })
	if err := waitHeld(ctx, c, []string{"r3"}, 50*time.Millisecond, true); !errors.Is(err, exitCode(waitTimeout)) {
		t.Errorf("never held: %v", err)
	}
}

func TestWaitEndpoint(t *testing.T) {
	holdPoll = 10 * time.Millisecond
	h := &holdDaemon{ep: daemon.EndpointControl{Endpoint: "e", State: "pausing"}}
	srv := httptest.NewServer(h)
	defer srv.Close()
	c := &client{base: srv.URL}
	ctx := context.Background()
	go func() {
		time.Sleep(50 * time.Millisecond)
		h.set(func(h *holdDaemon) { h.ep.State = "paused" })
	}()
	if out, err := waitEndpoint(ctx, c, "e", "pause", time.Second); err != nil || out.State != "paused" {
		t.Fatalf("pause: %+v %v", out, err)
	}
	h.set(func(h *holdDaemon) { h.ep.State, h.ep.Detail = "failed", "the on_resume hook failed" })
	if out, err := waitEndpoint(ctx, c, "e", "resume", time.Second); !errors.Is(err, exitCode(1)) || out.Detail == "" {
		t.Errorf("failed: %+v %v", out, err)
	}
	h.set(func(h *holdDaemon) { h.ep.State = "resuming" })
	if _, err := waitEndpoint(ctx, c, "e", "resume", 50*time.Millisecond); !errors.Is(err, exitCode(waitTimeout)) {
		t.Errorf("timeout: %v", err)
	}
}

// An abort says what it costs and what keeps the run.
func TestAbortCost(t *testing.T) {
	start := time.Now().Add(-23*time.Minute - 10*time.Second)
	s := abortCost("r1", &start, "")
	if !strings.Contains(s, "aborted after 23m 10s") || !strings.Contains(s, "its work is lost") || !strings.Contains(s, "run pause r1") {
		t.Errorf("%q", s)
	}
	if s := abortCost("r1", nil, "dry run: "); !strings.HasPrefix(s, "dry run: r1: would be aborted;") {
		t.Errorf("%q", s)
	}
}
