package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"sort"
	"strings"
	"time"

	"github.com/mann1x/automaticum/internal/config"
	"github.com/mann1x/automaticum/internal/human"
	"github.com/mann1x/automaticum/internal/run"
)

// An endpoint's pause (D162) frees the server a GPU runs for something else
// without losing a run: every run in flight on the endpoint is held before
// its next model request (050 §4, D83), nothing new starts on it, and only
// once every one is held with no request open does the daemon free the
// server: on an Ollama or xOllama endpoint it drops the models, and the
// endpoint's on_pause hook, when it has one, does the rest (stop a vLLM
// server, say). A resume runs the on_resume hook, waits until the server
// serves the held runs' models again, and only then lets them go on.

// EndpointPause is an endpoint paused by `endpoint pause`, kept in the
// control file so that a restarted daemon starts nothing on it either.
type EndpointPause struct {
	At time.Time `json:"at"`
	// State is pausing (runs being held), paused (every run held, the
	// server freed), resuming (the hook and the wait for the server) or
	// failed (Detail says what; the runs stay held).
	State     string `json:"state"`
	Detail    string `json:"detail,omitempty"`
	KeepModel bool   `json:"keep_model,omitempty"`
	// Hook is the last hook's command or request and what it answered.
	Hook string `json:"hook,omitempty"`
	// Runs are the runs held for the pause.
	Runs []string `json:"runs,omitempty"`
}

// EndpointControl is the answer to an endpoint's pause, resume and state.
type EndpointControl struct {
	Endpoint string `json:"endpoint"`
	// State is running (not paused), pausing, paused, resuming, failed, or
	// resumed in the answer to a resume that has let the runs go.
	State    string        `json:"state"`
	Since    *time.Time    `json:"since,omitempty"`
	Detail   string        `json:"detail,omitempty"`
	Hook     string        `json:"hook,omitempty"`
	OnPause  string        `json:"on_pause"`
	OnResume string        `json:"on_resume"`
	Runs     []EndpointRun `json:"runs,omitempty"`
	DryRun   bool          `json:"dry_run,omitempty"`
}

// EndpointRun is a run in flight on an endpoint and its hold.
type EndpointRun struct {
	Run       string     `json:"run"`
	Lane      string     `json:"lane"`
	Held      bool       `json:"held"`
	HeldSince *time.Time `json:"held_since,omitempty"`
	Pausing   bool       `json:"pausing,omitempty"`
}

// holdRun asks a run in flight to hold before its next model request.
func (d *Daemon) holdRun(h holder, f *flight) error {
	if err := h.Hold(f.runID); err != nil {
		return err
	}
	f.setAsked(true)
	return nil
}

// releaseRun lets a held run go on, unless its endpoint is paused: its
// server may be stopped, and the run's next request would fail it.
// It is called without d.mu held.
func (d *Daemon) releaseRun(h holder, f *flight) error {
	d.mu.Lock()
	p := d.ctl.EndpointPaused[f.endpoint]
	d.mu.Unlock()
	if p != nil {
		return fmt.Errorf("its endpoint %s is paused; `automaticum endpoint resume %s` lets it go on", f.endpoint, f.endpoint)
	}
	return d.forceRelease(h, f)
}

func (d *Daemon) forceRelease(h holder, f *flight) error {
	if err := h.Release(f.runID); err != nil {
		return err
	}
	f.setAsked(false)
	return nil
}

// endpointFlights are the runs in flight on an endpoint, by lane.
func (d *Daemon) endpointFlights(name string) []*flight {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []*flight
	for _, f := range d.flights {
		if f.endpoint == name {
			out = append(out, f)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].item.Lane < out[j].item.Lane })
	return out
}

// endpointPaused says why nothing starts on an endpoint, or "".
// It is called without d.mu held.
func (d *Daemon) endpointPaused(name string) string {
	d.mu.Lock()
	defer d.mu.Unlock()
	if p := d.ctl.EndpointPaused[name]; p != nil {
		return fmt.Sprintf("endpoint %s is paused (%s since %s)", name, p.State, p.At.Format(time.RFC3339))
	}
	return ""
}

// endpointControl is an endpoint's state for a client.
func (d *Daemon) endpointControl(ep *config.Endpoint) EndpointControl {
	out := EndpointControl{Endpoint: ep.Name, State: "running", OnPause: ep.OnPause.Describe(), OnResume: ep.OnResume.Describe()}
	d.mu.Lock()
	if p := d.ctl.EndpointPaused[ep.Name]; p != nil {
		at := p.At
		out.State, out.Since, out.Detail, out.Hook = p.State, &at, p.Detail, p.Hook
	}
	d.mu.Unlock()
	for _, f := range d.endpointFlights(ep.Name) {
		held, since, pausing := f.holdState()
		r := EndpointRun{Run: f.runID, Lane: f.item.Lane, Held: held, Pausing: pausing}
		if held {
			s := since.UTC()
			r.HeldSince = &s
		}
		out.Runs = append(out.Runs, r)
	}
	return out
}

// setEndpointPause changes a paused endpoint's state if it is still the
// pause p, and says whether it was.
func (d *Daemon) setEndpointPause(name string, p *EndpointPause, change func(*EndpointPause)) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.ctl.EndpointPaused[name] != p {
		return false
	}
	change(p)
	if err := d.saveControl(); err != nil {
		d.Log.Error("the control file", "error", err)
	}
	return true
}

// pauseEndpoint holds every run in flight on the endpoint, waits until each
// is held or has ended, then frees the server. A resume asked meanwhile
// ends it: p is then no longer the endpoint's pause.
func (d *Daemon) pauseEndpoint(ep *config.Endpoint, p *EndpointPause) {
	log := d.Log.With("endpoint", ep.Name)
	h, canHold := d.Runner.(holder)
	for {
		d.mu.Lock()
		current := d.ctl.EndpointPaused[ep.Name] == p && p.State == "pausing"
		d.mu.Unlock()
		if !current {
			return
		}
		all := true
		var runs []string
		// Read again each time: a run that started just as the pause was
		// asked is held too.
		for _, f := range d.endpointFlights(ep.Name) {
			held, over := f.holding()
			if over {
				continue
			}
			runs = append(runs, f.runID)
			if held {
				continue
			}
			all = false
			if _, _, pausing := f.holdState(); !pausing && canHold {
				if err := d.holdRun(h, f); err != nil {
					log.Warn("a run on the paused endpoint could not be asked to hold", "run", f.runID, "error", err)
				}
			}
		}
		d.setEndpointPause(ep.Name, p, func(p *EndpointPause) { p.Runs = runs })
		if all {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Info("every run on the endpoint is held; the server is freed")
	detail := "every run held with no request open"
	if run.Ollama(ep) && !p.KeepModel {
		if key, err := d.Local.APIKey(ep); err == nil {
			dropped, err := run.Unload(context.Background(), d.hookHTTP(90*time.Second), ep, key, "")
			if err != nil {
				log.Warn("the endpoint did not drop its models for the pause", "error", err)
				detail += "; the server did not drop its models: " + err.Error()
			} else {
				detail += "; the server dropped " + listOrNone(dropped)
			}
		}
	}
	if ep.OnPause == nil {
		d.setEndpointPause(ep.Name, p, func(p *EndpointPause) {
			p.State, p.Detail = "paused", detail+"; no on_pause hook: the server is the operator's to free"
		})
		return
	}
	out, err := d.runHook(context.Background(), ep, "pause", ep.OnPause)
	d.setEndpointPause(ep.Name, p, func(p *EndpointPause) {
		p.Hook = hookReport(ep.OnPause, out, err)
		if err != nil {
			p.State, p.Detail = "failed", detail+"; the on_pause hook failed: "+err.Error()+"; the runs stay held"
			return
		}
		p.State, p.Detail = "paused", detail+"; the on_pause hook ran"
	})
	if err != nil {
		log.Error("the on_pause hook failed; the runs stay held", "error", err)
	} else {
		log.Info("the on_pause hook ran")
	}
}

// resumeEndpoint runs the on_resume hook, waits until the server serves the
// held runs' models again, then lets the runs go on and lifts the pause. A
// run still held by `lane pause`, `batch pause` or `run pause` stays held;
// one held by `run pause` alone is let go, as the endpoint's pause took it
// over. It returns the runs released, or an error with the runs still held.
func (d *Daemon) resumeEndpoint(ctx context.Context, ep *config.Endpoint, p *EndpointPause, why string) ([]string, error) {
	log := d.Log.With("endpoint", ep.Name, "by", why)
	fail := func(err error) ([]string, error) {
		d.setEndpointPause(ep.Name, p, func(p *EndpointPause) {
			p.State, p.Detail = "failed", err.Error()+"; the runs stay held"
		})
		log.Error("the endpoint could not be resumed; its runs stay held", "error", err)
		return nil, err
	}
	if ep.OnResume != nil {
		out, err := d.runHook(ctx, ep, "resume", ep.OnResume)
		d.setEndpointPause(ep.Name, p, func(p *EndpointPause) { p.Hook = hookReport(ep.OnResume, out, err) })
		if err != nil {
			return fail(fmt.Errorf("the on_resume hook failed: %w", err))
		}
	}
	if err := d.waitServing(ctx, ep); err != nil {
		return fail(err)
	}
	d.mu.Lock()
	if d.ctl.EndpointPaused[ep.Name] == p {
		delete(d.ctl.EndpointPaused, ep.Name)
	}
	if err := d.saveControl(); err != nil {
		d.Log.Error("the control file", "error", err)
	}
	d.mu.Unlock()
	var released []string
	h, ok := d.Runner.(holder)
	for _, f := range d.endpointFlights(ep.Name) {
		d.mu.Lock()
		_, lanePaused := d.ctl.LaneHeld[f.item.Lane]
		_, batchPaused := d.ctl.Held[f.item.Batch]
		d.mu.Unlock()
		if lanePaused || (batchPaused && f.item.Batch != "") || !ok {
			continue
		}
		if err := d.forceRelease(h, f); err != nil {
			log.Error("a held run could not be released", "run", f.runID, "error", err)
			continue
		}
		released = append(released, f.runID)
	}
	log.Info("the endpoint is resumed", "released", strings.Join(released, ", "))
	d.poke()
	return released, nil
}

// waitServing waits until the server serves every model the endpoint's
// runs in flight use, or the on_resume hook's ready_timeout_s runs out.
// With no run in flight it asks only that the server answers.
func (d *Daemon) waitServing(ctx context.Context, ep *config.Endpoint) error {
	models := map[string]bool{}
	for _, f := range d.endpointFlights(ep.Name) {
		if arm, _, err := d.armFor(f.item.Batch, f.item.Arm); err == nil {
			models[arm.Model.Model] = true
		}
	}
	if len(models) == 0 {
		models[""] = true
	}
	key, err := d.Local.APIKey(ep)
	if err != nil {
		return err
	}
	limit := ep.OnResume.ReadyTimeout()
	deadline := time.Now().Add(limit)
	hc := d.hookHTTP(30 * time.Second)
	every := d.readyEvery
	if every == 0 {
		every = 5 * time.Second
	}
	var last error
	for {
		last = nil
		for m := range models {
			if m == "" {
				last = errors.Join(last, serverAnswers(ctx, hc, ep, key))
				continue
			}
			if _, err := run.Probe(ctx, hc, ep, key, m); err != nil {
				last = errors.Join(last, err)
			}
		}
		if last == nil {
			return nil
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return fmt.Errorf("the server did not serve the runs' models within %s: %v", human.Duration(limit), last)
		}
		select {
		case <-ctx.Done():
		case <-time.After(every):
		}
	}
}

// serverAnswers asks the server for its models (an OpenAI-compatible
// server) or its version (Ollama, xOllama) and wants 200.
func serverAnswers(ctx context.Context, hc *http.Client, ep *config.Endpoint, key string) error {
	path := "/models"
	if run.Ollama(ep) {
		path = "/api/version"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ep.BaseURL, "/")+path, nil)
	if err != nil {
		return err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("endpoint %s does not answer %s", ep.Name, path)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("endpoint %s: %s gave status %d", ep.Name, path, resp.StatusCode)
	}
	return nil
}

func (d *Daemon) hookHTTP(timeout time.Duration) *http.Client {
	if d.HTTP != nil {
		return d.HTTP
	}
	return &http.Client{Timeout: timeout}
}

// maxHookOutput bounds what a hook's output keeps.
const maxHookOutput = 16 << 10

// runHook runs an endpoint's hook: its command on the daemon's host, or
// its request. It returns what the hook printed or answered.
func (d *Daemon) runHook(ctx context.Context, ep *config.Endpoint, which string, h *config.Hook) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, h.Timeout())
	defer cancel()
	d.Log.Info("the endpoint's hook runs", "endpoint", ep.Name, "hook", "on_"+which, "does", h.Describe())
	var out string
	var err error
	if len(h.Command) > 0 {
		cmd := exec.CommandContext(ctx, h.Command[0], h.Command[1:]...)
		cmd.Env = append(os.Environ(), "AUTOMATICUM_ENDPOINT="+ep.Name, "AUTOMATICUM_HOOK="+which, "AUTOMATICUM_BASE_URL="+ep.BaseURL)
		cmd.Dir = d.Local.Dir
		var buf capped
		cmd.Stdout, cmd.Stderr = &buf, &buf
		// A command that starts a server in the background may leave it
		// holding the output: it is not waited for once the command ends.
		cmd.WaitDelay = 5 * time.Second
		err = cmd.Run()
		if errors.Is(err, exec.ErrWaitDelay) {
			err = nil
		}
		out = buf.String()
	} else {
		method := strings.ToUpper(h.Method)
		if method == "" {
			method = http.MethodPost
		}
		var req *http.Request
		req, err = http.NewRequestWithContext(ctx, method, h.URL, strings.NewReader(h.Body))
		if err == nil {
			for k, v := range h.Headers {
				req.Header.Set(k, v)
			}
			if h.Body != "" && req.Header.Get("Content-Type") == "" {
				req.Header.Set("Content-Type", "application/json")
			}
			var resp *http.Response
			resp, err = d.hookHTTP(h.Timeout()).Do(req)
			if err == nil {
				b, _ := io.ReadAll(io.LimitReader(resp.Body, maxHookOutput))
				resp.Body.Close()
				out = string(b)
				if resp.StatusCode < 200 || resp.StatusCode > 299 {
					err = fmt.Errorf("the request was answered with status %d", resp.StatusCode)
				}
			}
		}
	}
	if ctx.Err() == context.DeadlineExceeded {
		err = fmt.Errorf("it did not end within %s", human.Duration(h.Timeout()))
	}
	return strings.TrimSpace(out), err
}

// capped keeps the first maxHookOutput bytes written to it.
type capped struct{ b bytes.Buffer }

func (c *capped) Write(p []byte) (int, error) {
	if room := maxHookOutput - c.b.Len(); room > 0 {
		c.b.Write(p[:min(len(p), room)])
	}
	return len(p), nil
}

func (c *capped) String() string { return c.b.String() }

func hookReport(h *config.Hook, out string, err error) string {
	s := h.Describe()
	if err != nil {
		s += ": " + err.Error()
	} else {
		s += ": ok"
	}
	if out != "" {
		s += "\n" + out
	}
	return s
}

func listOrNone(s []string) string {
	if len(s) == 0 {
		return "nothing"
	}
	return strings.Join(s, ", ")
}

// resumePausedForDrain resumes, for a drain of the daemon, each paused
// endpoint with runs held on it and an on_resume hook, so that the drain
// ends with their verdicts (D119, D162). An endpoint without the hook keeps
// its runs held: its server is the operator's, and `endpoint resume` or a
// second signal ends the wait.
func (d *Daemon) resumePausedForDrain() {
	d.mu.Lock()
	type paused struct {
		name string
		p    *EndpointPause
	}
	var ps []paused
	for name, p := range d.ctl.EndpointPaused {
		ps = append(ps, paused{name, p})
	}
	d.mu.Unlock()
	for _, x := range ps {
		ep := d.Local.Endpoint(x.name)
		if ep == nil || len(d.endpointFlights(x.name)) == 0 {
			continue
		}
		if ep.OnResume == nil {
			d.Log.Warn("the drain waits: runs are held on a paused endpoint without an on_resume hook; `automaticum endpoint resume` lets them finish, a second signal aborts them", "endpoint", x.name)
			continue
		}
		ok := d.setEndpointPause(x.name, x.p, func(p *EndpointPause) {
			p.State, p.Detail = "resuming", "resumed by the daemon's drain"
		})
		if ok {
			go d.resumeEndpoint(context.Background(), ep, x.p, "drain")
		}
	}
}

// handleEndpointPause is POST /v1/endpoints/{name}/pause.
func (d *Daemon) handleEndpointPause(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ep := d.Local.Endpoint(name)
	if ep == nil {
		fail(w, http.StatusNotFound, "there is no endpoint %s", name)
		return
	}
	if ep.Cell {
		fail(w, http.StatusConflict, "endpoint %s is a cell's: its server is the caller's (065 §2)", name)
		return
	}
	if _, ok := d.Runner.(holder); !ok {
		fail(w, http.StatusNotImplemented, "this daemon cannot hold a run")
		return
	}
	var req struct {
		KeepModel bool `json:"keep_model"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	d.mu.Lock()
	p := d.ctl.EndpointPaused[name]
	d.mu.Unlock()
	if p != nil && p.State != "failed" {
		reply(w, http.StatusOK, d.endpointControl(ep))
		return
	}
	if dryRun(r) {
		out := d.endpointControl(ep)
		out.State, out.DryRun = "pausing", true
		out.Detail = "every run in flight held before its next model request, nothing new started; once all are held: "
		switch {
		case ep.OnPause != nil:
			out.Detail += "the on_pause hook runs"
		case run.Ollama(ep) && !req.KeepModel:
			out.Detail += "the server drops its models"
		default:
			out.Detail += "the server is the operator's to free"
		}
		reply(w, http.StatusOK, out)
		return
	}
	p = &EndpointPause{At: time.Now().UTC(), State: "pausing", KeepModel: req.KeepModel}
	d.mu.Lock()
	d.ctl.EndpointPaused[name] = p
	err := d.saveControl()
	d.mu.Unlock()
	if err != nil {
		fail(w, http.StatusInternalServerError, "the control file: %v", err)
		return
	}
	go d.pauseEndpoint(ep, p)
	out := d.endpointControl(ep)
	reply(w, http.StatusAccepted, out)
}

// handleEndpointResume is POST /v1/endpoints/{name}/resume. The hook and
// the wait for the server can take minutes: the answer comes at once and
// GET /v1/endpoints/{name} follows it.
func (d *Daemon) handleEndpointResume(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ep := d.Local.Endpoint(name)
	if ep == nil {
		fail(w, http.StatusNotFound, "there is no endpoint %s", name)
		return
	}
	d.mu.Lock()
	p := d.ctl.EndpointPaused[name]
	d.mu.Unlock()
	if p == nil {
		fail(w, http.StatusConflict, "endpoint %s is not paused", name)
		return
	}
	if p.State == "resuming" {
		reply(w, http.StatusOK, d.endpointControl(ep))
		return
	}
	if dryRun(r) {
		out := d.endpointControl(ep)
		out.State, out.DryRun = "resuming", true
		out.Detail = "the server asked until it serves the runs' models, then the runs let go"
		if ep.OnResume != nil {
			out.Detail = "the on_resume hook runs, then " + out.Detail
		}
		reply(w, http.StatusOK, out)
		return
	}
	d.setEndpointPause(name, p, func(p *EndpointPause) { p.State, p.Detail = "resuming", "" })
	go d.resumeEndpoint(context.Background(), ep, p, "operator")
	reply(w, http.StatusAccepted, d.endpointControl(ep))
}

// handleEndpointState is GET /v1/endpoints/{name}: whether it is paused, and
// its runs in flight with their holds.
func (d *Daemon) handleEndpointState(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	ep := d.Local.Endpoint(name)
	if ep == nil {
		fail(w, http.StatusNotFound, "there is no endpoint %s", name)
		return
	}
	reply(w, http.StatusOK, d.endpointControl(ep))
}

// pausedEndpoints lists the paused endpoints for `status`.
func (d *Daemon) pausedEndpoints() []EndpointControl {
	d.mu.Lock()
	var names []string
	for name := range d.ctl.EndpointPaused {
		names = append(names, name)
	}
	d.mu.Unlock()
	sort.Strings(names)
	var out []EndpointControl
	for _, name := range names {
		if ep := d.Local.Endpoint(name); ep != nil {
			out = append(out, d.endpointControl(ep))
		} else {
			out = append(out, EndpointControl{Endpoint: name, State: "paused", Detail: "not in the configuration"})
		}
	}
	return out
}
