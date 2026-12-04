package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mann1x/automaticum/internal/config"
	"github.com/mann1x/automaticum/internal/run"
	"github.com/mann1x/automaticum/internal/store"
)

// noteRunner is a fakeRunner whose holds are reported as the runner reports
// them: a "held" note once the request being answered has finished, which
// the test decides (heldNow), and a "released" note on release.
type noteRunner struct {
	*fakeRunner
	mu       sync.Mutex
	lines    map[string]func([]byte)
	asked    map[string]bool
	released []string
	// auto reports the hold at once, as a run with no request open.
	auto bool
}

func newNoteRunner(f *fakeRunner) *noteRunner {
	return &noteRunner{fakeRunner: f, lines: map[string]func([]byte){}, asked: map[string]bool{}}
}

func (n *noteRunner) Execute(ctx context.Context, req run.Request) (*store.Run, error) {
	n.mu.Lock()
	n.lines[req.ID] = req.OnLine
	n.mu.Unlock()
	return n.fakeRunner.Execute(ctx, req)
}

func (n *noteRunner) Hold(id string) error {
	n.mu.Lock()
	n.asked[id] = true
	auto := n.auto
	n.mu.Unlock()
	if auto {
		n.heldNow(id)
	}
	return nil
}

func (n *noteRunner) Release(id string) error {
	n.mu.Lock()
	was := n.asked[id]
	delete(n.asked, id)
	n.released = append(n.released, id)
	line := n.lines[id]
	n.mu.Unlock()
	if was && line != nil {
		line([]byte(`{"k":"runner","note":"released"}`))
	}
	return nil
}

// heldNow is the runner reaching the hold: its request has finished.
func (n *noteRunner) heldNow(id string) {
	n.mu.Lock()
	line := n.lines[id]
	n.mu.Unlock()
	line([]byte(`{"k":"runner","note":"held"}`))
}

func (n *noteRunner) releasedRuns() []string {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]string(nil), n.released...)
}

// serverRig is an OpenAI-compatible model server that answers only while
// its "up" file exists, and the endpoint's hooks that remove and make it:
// on_pause stops the server, on_resume starts it.
func serverRig(t *testing.T, g *rig) (dir string) {
	t.Helper()
	dir = t.TempDir()
	up := filepath.Join(dir, "up")
	os.WriteFile(up, nil, 0o644)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, err := os.Stat(up); err != nil || r.URL.Path != "/models" {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		w.Write([]byte(`{"data":[{"id":"stub:latest"}]}`))
	}))
	t.Cleanup(srv.Close)
	ep := g.d.Local.Endpoints["stub"]
	ep.Kind, ep.BaseURL, ep.Capacity = "openai-compatible", srv.URL, 1
	ep.OnPause = &config.Hook{Command: []string{"sh", "-c", `rm -f "$0"; echo "paused $AUTOMATICUM_ENDPOINT"`, up}}
	ep.OnResume = &config.Hook{Command: []string{"sh", "-c", `touch "$0"; echo started`, up}, ReadyTimeoutS: 5}
	g.d.readyEvery = 20 * time.Millisecond
	return dir
}

func (g *rig) endpointState(name string) EndpointControl {
	g.t.Helper()
	var out EndpointControl
	if code := g.call("GET", "/v1/endpoints/"+name, nil, &out); code != 200 {
		g.t.Fatalf("endpoint state: %d", code)
	}
	return out
}

func (g *rig) waitEndpoint(name, state string) EndpointControl {
	g.t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for {
		out := g.endpointState(name)
		if out.State == state {
			return out
		}
		if time.Now().After(deadline) {
			g.t.Fatalf("endpoint %s stays %s (%s), want %s", name, out.State, out.Detail, state)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// An endpoint's pause (D162): the hook frees the server only once every run
// is held with no request open; nothing starts meanwhile; nothing lets a
// run go while the endpoint is paused; the resume starts the server, waits
// until it serves, then lets the run go on, and it finishes.
func TestEndpointPause(t *testing.T) {
	g := newRig(t, false)
	g.runner.started = make(chan string, 4)
	g.runner.hold = make(chan struct{})
	n := newNoteRunner(g.runner)
	g.d.Runner = n
	dir := serverRig(t, g)
	go func() { g.d.Serve(g.ctx()); close(g.served) }()
	var resp StartResponse
	g.call("POST", "/v1/runs", StartRequest{Arm: "stub", Task: "answer", Count: 2}, &resp)
	first := <-g.runner.started

	var dry EndpointControl
	if code := g.call("POST", "/v1/endpoints/stub/pause?dry_run=1", nil, &dry); code != 200 || !dry.DryRun || !strings.Contains(dry.Detail, "on_pause hook") || g.endpointState("stub").State != "running" {
		t.Fatalf("dry run: %d %+v", code, dry)
	}
	var out EndpointControl
	if code := g.call("POST", "/v1/endpoints/stub/pause", nil, &out); code != 202 || out.State != "pausing" {
		t.Fatalf("pause: %d %+v", code, out)
	}
	// The request being answered has not finished: the run is pausing,
	// and the server is not touched.
	time.Sleep(100 * time.Millisecond)
	st := g.endpointState("stub")
	if st.State != "pausing" || len(st.Runs) != 1 || !st.Runs[0].Pausing || !exists(filepath.Join(dir, "up")) {
		t.Fatalf("before the hold: %+v", st)
	}
	var v RunView
	v = RunView{}
	g.call("GET", "/v1/runs/"+first, nil, &v)
	if !v.Pausing || v.Held || v.State != "running" {
		t.Errorf("pausing run: %+v", v)
	}
	n.heldNow(first)
	st = g.waitEndpoint("stub", "paused")
	if exists(filepath.Join(dir, "up")) || !strings.Contains(st.Hook, "paused stub") || !st.Runs[0].Held || st.Runs[0].HeldSince == nil {
		t.Fatalf("paused: %+v", st)
	}
	v = RunView{}
	g.call("GET", "/v1/runs/"+first, nil, &v)
	if !v.Held || v.HeldSince == nil || v.Pausing {
		t.Errorf("held run: %+v", v)
	}
	// Nothing starts on it: the second run waits, and says why.
	s := g.status()
	if len(s.Endpoints) != 1 || s.Endpoints[0].State != "paused" {
		t.Errorf("status: %+v", s.Endpoints)
	}
	// Nothing lets the run go while the endpoint is paused: its server is
	// stopped.
	if code := g.call("POST", "/v1/runs/"+first+"/resume", nil, nil); code != 409 {
		t.Errorf("run resume on a paused endpoint: %d", code)
	}
	var lc LaneControl
	g.call("POST", "/v1/lanes/lane-1/pause", nil, &lc)
	g.call("POST", "/v1/lanes/lane-1/resume", nil, &lc)
	if strings.HasPrefix(lc.Action, "not released") == false && len(n.releasedRuns()) != 0 {
		t.Errorf("lane resume let the run go: %+v %v", lc, n.releasedRuns())
	}
	if len(n.releasedRuns()) != 0 {
		t.Fatalf("released while the endpoint was paused: %v", n.releasedRuns())
	}
	// The resume: the hook starts the server, the daemon waits until it
	// serves the run's model, then lets the run go.
	if code := g.call("POST", "/v1/endpoints/stub/resume", nil, &out); code != 202 {
		t.Fatalf("resume: %d %+v", code, out)
	}
	st = g.waitEndpoint("stub", "running")
	if !exists(filepath.Join(dir, "up")) || len(n.releasedRuns()) != 1 || n.releasedRuns()[0] != first {
		t.Fatalf("resumed: %+v released %v", st, n.releasedRuns())
	}
	v = RunView{}
	g.call("GET", "/v1/runs/"+first, nil, &v)
	if v.Held || v.Pausing {
		t.Errorf("released run: %+v", v)
	}
	g.runner.hold <- struct{}{}
	g.waitFinished(first)
	if id := <-g.runner.started; id != resp.RunIDs[1] {
		t.Fatalf("after the resume, started %s", id)
	}
	close(g.runner.hold)
	g.waitFinished(resp.RunIDs[1])
	if r, _ := g.state.GetRun(context.Background(), first); r == nil || r.Verdict != store.Pass {
		t.Fatalf("the held run: %+v", r)
	}
}

// A hook that fails leaves the runs held and says so; a server that does
// not come back within ready_timeout_s too; a resume again once it can.
func TestEndpointPauseFailures(t *testing.T) {
	g := newRig(t, false)
	g.runner.started = make(chan string, 4)
	g.runner.hold = make(chan struct{})
	n := newNoteRunner(g.runner)
	n.auto = true
	g.d.Runner = n
	dir := serverRig(t, g)
	ep := g.d.Local.Endpoints["stub"]
	ep.OnPause = &config.Hook{Command: []string{"sh", "-c", "echo no such unit >&2; exit 3"}}
	go func() { g.d.Serve(g.ctx()); close(g.served) }()
	var resp StartResponse
	g.call("POST", "/v1/runs", StartRequest{Arm: "stub", Task: "answer"}, &resp)
	first := <-g.runner.started
	g.call("POST", "/v1/endpoints/stub/pause", nil, nil)
	st := g.waitEndpoint("stub", "failed")
	if !strings.Contains(st.Detail, "on_pause hook failed") || !strings.Contains(st.Hook, "no such unit") || !st.Runs[0].Held {
		t.Fatalf("failed hook: %+v", st)
	}
	// The server does not come back: on_resume does nothing.
	os.Remove(filepath.Join(dir, "up"))
	ep.OnResume = &config.Hook{Command: []string{"true"}, ReadyTimeoutS: 1}
	g.call("POST", "/v1/endpoints/stub/resume", nil, nil)
	st = g.waitEndpoint("stub", "failed")
	if !strings.Contains(st.Detail, "did not serve") || len(n.releasedRuns()) != 0 {
		t.Fatalf("server not back: %+v released %v", st, n.releasedRuns())
	}
	os.WriteFile(filepath.Join(dir, "up"), nil, 0o644)
	g.call("POST", "/v1/endpoints/stub/resume", nil, nil)
	g.waitEndpoint("stub", "running")
	if r := n.releasedRuns(); len(r) != 1 || r[0] != first {
		t.Fatalf("released %v", r)
	}
	close(g.runner.hold)
	g.waitFinished(first)
}

// A drain of the daemon resumes a paused endpoint with an on_resume hook
// first, so the drain ends with the held run's verdict, not its loss.
func TestDrainResumesPausedEndpoint(t *testing.T) {
	g := newRig(t, false)
	g.runner.started = make(chan string, 4)
	g.runner.hold = make(chan struct{})
	n := newNoteRunner(g.runner)
	n.auto = true
	g.d.Runner = n
	dir := serverRig(t, g)
	go func() { g.d.Serve(g.ctx()); close(g.served) }()
	var resp StartResponse
	g.call("POST", "/v1/runs", StartRequest{Arm: "stub", Task: "answer"}, &resp)
	first := <-g.runner.started
	g.call("POST", "/v1/endpoints/stub/pause", nil, nil)
	g.waitEndpoint("stub", "paused")
	if code := g.call("POST", "/v1/drain", nil, nil); code != 200 {
		t.Fatalf("drain: %d", code)
	}
	g.waitEndpoint("stub", "running")
	if !exists(filepath.Join(dir, "up")) || len(n.releasedRuns()) != 1 {
		t.Fatalf("the drain did not resume the endpoint: released %v", n.releasedRuns())
	}
	close(g.runner.hold)
	<-g.served
	if r, _ := g.state.GetRun(context.Background(), first); r == nil || r.Verdict != store.Pass {
		t.Fatalf("the held run: %+v", r)
	}
}

// An abort answers when the run started, so the client can say what was
// lost (D163).
func TestAbortSaysStart(t *testing.T) {
	g := newRig(t, false)
	g.runner.started = make(chan string, 2)
	g.runner.hold = make(chan struct{})
	go func() { g.d.Serve(g.ctx()); close(g.served) }()
	var resp StartResponse
	g.call("POST", "/v1/runs", StartRequest{Arm: "stub", Task: "answer"}, &resp)
	id := <-g.runner.started
	var done Done
	if code := g.call("POST", "/v1/runs/"+id+"/abort?dry_run=1", nil, &done); code != 200 || done.StartedAt == nil || !strings.Contains(done.Detail, "lost") {
		t.Fatalf("dry abort: %d %+v", code, done)
	}
	var lc LaneControl
	if code := g.call("POST", "/v1/lanes/lane-1/abort", nil, &lc); code != 202 || lc.StartedAt == nil || !strings.Contains(lc.Action, "lost") {
		t.Fatalf("lane abort: %d %+v", code, lc)
	}
	g.waitFinished(id)
}

// A hook is a command or a request; a request answered other than 2xx and
// a command that does not end in time have failed; a command that leaves a
// server running in the background holding its output has not.
func TestRunHook(t *testing.T) {
	g := newRig(t, false)
	var got struct {
		method, token, body string
	}
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b := make([]byte, 64)
		n, _ := r.Body.Read(b)
		got.method, got.token, got.body = r.Method, r.Header.Get("X-Token"), string(b[:n])
		w.WriteHeader(status)
		w.Write([]byte("stopping"))
	}))
	defer srv.Close()
	ep := &config.Endpoint{Name: "e", BaseURL: "http://127.0.0.1:1"}
	ctx := context.Background()
	h := &config.Hook{URL: srv.URL + "/stop", Method: "put", Body: `{"id":1}`, Headers: map[string]string{"X-Token": "t"}}
	if out, err := g.d.runHook(ctx, ep, "pause", h); err != nil || out != "stopping" || got.method != "PUT" || got.token != "t" || got.body != `{"id":1}` {
		t.Errorf("request: %q %v %+v", out, err, got)
	}
	status = http.StatusInternalServerError
	if _, err := g.d.runHook(ctx, ep, "pause", h); err == nil || !strings.Contains(err.Error(), "500") {
		t.Errorf("500: %v", err)
	}
	if _, err := g.d.runHook(ctx, ep, "pause", &config.Hook{Command: []string{"sleep", "5"}, TimeoutS: 1}); err == nil || !strings.Contains(err.Error(), "did not end within") {
		t.Errorf("timeout: %v", err)
	}
	start := time.Now()
	out, err := g.d.runHook(ctx, ep, "resume", &config.Hook{Command: []string{"sh", "-c", `sleep 30 & echo "started $AUTOMATICUM_HOOK"`}})
	if err != nil || out != "started resume" || time.Since(start) > 15*time.Second {
		t.Errorf("background server: %q %v after %s", out, err, time.Since(start))
	}
}
