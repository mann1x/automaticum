package daemon

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/mann1x/automaticum/internal/config"
	"github.com/mann1x/automaticum/internal/detect"
	"github.com/mann1x/automaticum/internal/gate"
	"github.com/mann1x/automaticum/internal/ingest"
	"github.com/mann1x/automaticum/internal/run"
	"github.com/mann1x/automaticum/internal/store"
	"github.com/mann1x/automaticum/internal/task"
)

// The API's types. Every interface is a client of these.

// Status is the answer to GET /v1/status.
type Status struct {
	Version  string    `json:"version"`
	Started  time.Time `json:"started"`
	Draining bool      `json:"draining"`
	// Heartbeat is the last heartbeat (050 §6), none in the first ten
	// minutes.
	Heartbeat *Heartbeat `json:"heartbeat,omitempty"`
	// Config is the configuration in force and its last reload.
	Config *ConfigState `json:"config,omitempty"`
	Lanes  []LaneStatus `json:"lanes"`
	Queue  []QueueEntry `json:"queue"`
	// Endpoints are the endpoints paused by `endpoint pause` (D162).
	Endpoints []EndpointControl `json:"endpoints_paused,omitempty"`
}

// LaneStatus is one lane in a Status.
type LaneStatus struct {
	Lane      string    `json:"lane"`
	Host      string    `json:"host"`
	State     string    `json:"state"`
	RunID     string    `json:"run_id,omitempty"`
	Arm       string    `json:"arm,omitempty"`
	Task      string    `json:"task,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Endpoints []string  `json:"endpoints"`
	// Waiting is why the lane's next run has not started.
	Waiting string `json:"waiting,omitempty"`
	// Removed says a reload took the lane out of the configuration while
	// a run was in flight on it: the run finishes, nothing else starts.
	Removed bool `json:"removed,omitempty"`
	// Drained says the lane starts no run after the one in flight.
	Drained bool `json:"drained,omitempty"`
	// Quarantined is why the lane is out of use, when it is (050 §5).
	Quarantined string `json:"quarantined,omitempty"`
	// Reserved is the lane's reservation while it lasts (D125).
	Reserved *Reservation `json:"reserved,omitempty"`
}

// DoctorEntry is every gate's answer for one arm on one task on one lane.
type DoctorEntry struct {
	Lane  string        `json:"lane"`
	Arm   string        `json:"arm"`
	Task  string        `json:"task"`
	Gates []gate.Result `json:"gates"`
}

// QueueEntry is a queued run.
type QueueEntry struct {
	RunID      string    `json:"run_id"`
	Batch      string    `json:"batch,omitempty"`
	Arm        string    `json:"arm"`
	Task       string    `json:"task"`
	Lane       string    `json:"lane"`
	EnqueuedAt time.Time `json:"enqueued_at"`
	Running    bool      `json:"running"`
	// Stopped is why it does not start now: its lane is drained or its
	// batch paused.
	Stopped string `json:"stopped,omitempty"`
	// RetryOf is the run it retries.
	RetryOf string `json:"retry_of,omitempty"`
}

// StartRequest is the body of POST /v1/runs.
type StartRequest struct {
	Arm string `json:"arm,omitempty"`
	// Arms starts a batch of several arms, Count runs of each. Order says
	// how they are queued: "interleaved" (the default: one run of each arm
	// in turn, so that drift of the host does not land on one arm) or
	// "blocks" (all runs of one arm, then the next).
	Arms  []string `json:"arms,omitempty"`
	Order string   `json:"order,omitempty"`
	Task  string   `json:"task"`
	// Tasks puts several tasks in one batch, Count runs of each arm on
	// each, the tasks in turn within each round: a cell (065).
	Tasks []string `json:"tasks,omitempty"`
	// Suites adds every task of each suite, in the order the tasks are
	// read, after Task and Tasks; a task named twice this way runs once.
	Suites []string `json:"suites,omitempty"`
	Lane   string   `json:"lane,omitempty"`
	Count  int      `json:"count,omitempty"`
	// Key makes the command safe to repeat: a second request with the
	// same key starts nothing and answers with what the first one made.
	Key    string `json:"idempotency_key,omitempty"`
	DryRun bool   `json:"dry_run,omitempty"`
	// Cell runs the batch as a mode C cell (065 §3.1): on the caller's
	// endpoint, with the caller's values, on Cell.NLanes lanes. It needs a
	// key and one arm.
	Cell *CellSpec `json:"cell,omitempty"`
	// CaptureRequests makes every run of the batch save the model requests
	// and responses as the SDK sent and read them (D104). It changes
	// nothing that is sent, so it is no part of the arm.
	CaptureRequests bool `json:"capture_requests,omitempty"`
	// Heldout keeps the batch's runs out of a training export (D115):
	// GET /v1/runs/{id}/export refuses them unless it is asked with
	// ?heldout=1. Like the capture, it changes nothing that is sent.
	Heldout bool `json:"heldout,omitempty"`
	// Seeds is the batch's seed list (D159): the k-th run of every arm on
	// every task is given Seeds[k] as its sampler seed, so the arms' runs
	// pair by task and seed. Count is its length (a Count that differs is
	// refused); no arm may state sampler.seed. Like the limits, it is no
	// part of the arm.
	Seeds []int `json:"seeds,omitempty"`
	// Limits are the batch's own wall and idle limits (D107), in place of
	// the arm's and the task's; they may lengthen a run.
	Limits *run.Override `json:"limits,omitempty"`
	// Priority orders the batch's runs against the others' (D125): higher
	// first; equal priorities keep the queue's order.
	Priority int `json:"priority,omitempty"`
	// Cohort and DeclaredVariable make the batch a cell of a cohort that
	// differs in that variable, a basis fact or an arm field (D120).
	Cohort           string `json:"cohort,omitempty"`
	DeclaredVariable string `json:"declared_variable,omitempty"`
	// NoPreflight queues the runs without asking the endpoint first. By
	// default each arm's endpoint is probed before anything is queued: a
	// server that answers without the arm's model, or whose template,
	// sampler or thinking a gate refuses, refuses the batch now rather
	// than skipping every run of it (050 §4.1). A server that does not
	// answer at all is queued for, with a warning.
	NoPreflight bool `json:"no_preflight,omitempty"`
	// Client is who started the batch: the Automaticum-Client header of
	// the request, or the campaign's starter (010 §5).
	Client string `json:"-"`
}

// StartResponse says what was, or would be, queued.
type StartResponse struct {
	Batch  string   `json:"batch"`
	RunIDs []string `json:"run_ids"`
	Lane   string   `json:"lane"`
	// Lanes are a mode C cell's lanes, its runs spread across them in turn.
	Lanes []string `json:"lanes,omitempty"`
	ArmID string   `json:"arm_id"`
	// ArmIDs holds every arm of the batch by name, when there are several.
	ArmIDs map[string]string `json:"arm_ids,omitempty"`
	// Order is the arm of each run, in the order they are queued; Tasks
	// the task of each, when the batch has several.
	Order []string `json:"order,omitempty"`
	Tasks []string `json:"tasks,omitempty"`
	Task  string   `json:"task,omitempty"`
	Image string   `json:"image,omitempty"`
	// Images is the lane image of each task, when the batch has several.
	Images   map[string]string `json:"images,omitempty"`
	DryRun   bool              `json:"dry_run,omitempty"`
	Repeated bool              `json:"repeated,omitempty"` // the key had been used
	// Warnings are what the preflight could not check: an endpoint that
	// did not answer. The runs were queued all the same.
	Warnings []string `json:"warnings,omitempty"`
	// Seeds is the seed of each run, in the order they are queued, when
	// the batch has a seed list (D159).
	Seeds []int `json:"seeds,omitempty"`
}

// RunView is a run as the API shows it.
type RunView struct {
	ID            string    `json:"id"`
	State         string    `json:"state"` // queued, running, finished
	Batch         string    `json:"batch,omitempty"`
	Campaign      string    `json:"campaign,omitempty"`
	Task          string    `json:"task"`
	TaskVersion   int       `json:"task_version,omitempty"`
	Arm           string    `json:"arm,omitempty"`
	ArmID         string    `json:"arm_id,omitempty"`
	Lane          string    `json:"lane"`
	Host          string    `json:"host,omitempty"`
	Verdict       string    `json:"verdict,omitempty"`
	VerdictReason string    `json:"verdict_reason,omitempty"`
	PriorVerdict  string    `json:"prior_verdict,omitempty"`
	AgentEnd      string    `json:"agent_end,omitempty"`
	Claimed       *bool     `json:"claimed_success,omitempty"`
	StartedAt     time.Time `json:"started_at,omitzero"`
	EndedAt       time.Time `json:"ended_at,omitzero"`
	WallMS        int64     `json:"wall_ms,omitempty"`
	Provider      string    `json:"provider,omitempty"`
	Model         string    `json:"model,omitempty"`
	Endpoint      string    `json:"endpoint,omitempty"`
	Thinking      string    `json:"thinking,omitempty"`
	SDKRelease    string    `json:"sdk_release,omitempty"`
	// Overrides are the values the run's arm stated in place of the
	// plugin's own resolution (config.Arm.Overrides, D165): run show
	// prints them first.
	Overrides []string `json:"overrides,omitempty"`
	// Seed is the run's own sampler seed from its batch's seed list (D159).
	Seed *int `json:"seed,omitempty"`
	// Cpuset is the host CPUs the run's lane pinned its containers to
	// (D160).
	Cpuset   string `json:"cpuset,omitempty"`
	Imported bool   `json:"imported,omitempty"`
	// Paused says that the run was held at least once; the time held is
	// not in its wall time (050 §4).
	Paused bool `json:"paused,omitempty"`
	// Held says that a run in flight is held now, with no request open,
	// since HeldSince; Pausing that a hold is asked for and the request
	// being answered has not finished yet. State stays running (D163).
	Held      bool       `json:"held,omitempty"`
	HeldSince *time.Time `json:"held_since,omitempty"`
	Pausing   bool       `json:"pausing,omitempty"`
	// RetryOf is the run this one retries; RetriedBy the run that retries
	// this one.
	RetryOf     string          `json:"retry_of,omitempty"`
	RetriedBy   string          `json:"retried_by,omitempty"`
	ResolvedArm json.RawMessage `json:"resolved_arm,omitempty"`
	Provenance  json.RawMessage `json:"provenance,omitempty"`
	Blobs       []BlobView      `json:"blobs,omitempty"`
	Metrics     []MetricView    `json:"metrics,omitempty"`
	Findings    []FindingView   `json:"findings,omitempty"`
	// Settings are the run's sampling and thinking parameters as they
	// were in effect (070 §4.1).
	Settings []ingest.Setting `json:"settings,omitempty"`
	// Baseline is the arm the run's arm is set against, and what differs
	// (070 §1.1, D130).
	Baseline *ArmBaseline `json:"baseline,omitempty"`
	// DryRun says the answer is what a control would do; nothing changed.
	DryRun bool `json:"dry_run,omitempty"`
}

// MetricView is one number measured on a run.
type MetricView struct {
	Name  string  `json:"name"`
	Value float64 `json:"value"`
}

// FindingView is something a detector found in a run.
type FindingView struct {
	Detector string          `json:"detector"`
	Version  string          `json:"detector_version,omitempty"`
	Severity string          `json:"severity,omitempty"`
	Turn     int             `json:"turn"`
	Count    int             `json:"count"`
	Evidence json.RawMessage `json:"evidence,omitempty"`
}

// ReanalyseRequest names the runs to derive again: one run, one batch, or
// with neither every run this harness made.
type ReanalyseRequest struct {
	Run   string `json:"run,omitempty"`
	Batch string `json:"batch,omitempty"`
	// Imported also takes the runs of the older harness, which get the
	// detectors' findings only.
	Imported bool `json:"imported,omitempty"`
	// Where narrows the runs by their fields: "key=value" joined by commas
	// (suite, task, arm, arm_id, model, verdict, lane, batch, since, until).
	Where string `json:"where,omitempty"`
	// Detector names one detector: every run is analysed whole, as always,
	// and the answer says, for each run, how that detector's firings
	// changed.
	Detector string `json:"detector,omitempty"`
}

// DetectView is what the detector library says about one run, computed now
// from stored material; nothing is written.
type DetectView struct {
	Run      string                `json:"run"`
	Version  string                `json:"detector_version"`
	Blocks   int                   `json:"blocks"`
	Calls    int                   `json:"tool_calls"`
	Hits     []BlockHit            `json:"hits"`
	Repeated []detect.RepeatedCall `json:"repeated_tool_calls"`
}

// BlockHit is one detector firing on one block of a run.
type BlockHit struct {
	Turn    int    `json:"turn"`
	Channel string `json:"channel"`
	Chars   int    `json:"chars"`
	detect.Hit
}

// ReanalyseStatus is the state of the daemon's one reanalysis: the one
// running, or the last one that ran.
type ReanalyseStatus struct {
	Running bool              `json:"running"`
	Request ReanalyseRequest  `json:"request"`
	Total   int               `json:"total"`
	Done    int               `json:"done"`
	Failed  map[string]string `json:"failed,omitempty"` // by run, why
	Started time.Time         `json:"started,omitzero"`
	Ended   time.Time         `json:"ended,omitzero"`
	DryRun  bool              `json:"dry_run,omitempty"`
	// Changed is, with a detector named, each run whose firings of it
	// changed: "before → after".
	Changed map[string]string `json:"changed,omitempty"`
}

// BlobView is one piece of a run's raw material.
type BlobView struct {
	Kind string `json:"kind"`
	Name string `json:"name,omitempty"`
	Hash string `json:"hash"`
	Size int64  `json:"size"`
}

func view(r *store.Run, full bool) RunView {
	v := RunView{
		ID: r.ID, State: "finished", Batch: r.Batch, Campaign: r.Campaign, Task: r.Suite + "/" + r.TaskID, TaskVersion: r.TaskVersion, ArmID: r.ArmID,
		Lane: r.Lane, Host: r.Host, Verdict: string(r.Verdict), VerdictReason: r.VerdictReason, PriorVerdict: string(r.PriorVerdict),
		AgentEnd: r.AgentEnd, Claimed: r.ClaimedSuccess, StartedAt: r.StartedAt, EndedAt: r.EndedAt, WallMS: r.WallMS,
		Provider: r.Provider, Model: r.Model, Endpoint: r.Endpoint, Thinking: r.Thinking, SDKRelease: r.Harness, Imported: r.Imported, Paused: r.Paused,
	}
	// The arm's name, as the record says it (its resolved arm, else what
	// was asked); an imported run may not say.
	v.Arm = func() string { it, _ := askedOf(r); return it.Arm }()
	if full {
		v.ResolvedArm, v.Provenance = r.Arm, r.Provenance
	}
	v.Seed = runSeed(r.Provenance)
	v.Cpuset = runCpuset(r.Provenance)
	v.Overrides = config.ResolvedOverrides(r.Arm)
	return v
}

// runCpuset is the cpuset a run's lane pinned its containers to (D160),
// as its provenance records it.
func runCpuset(provenance json.RawMessage) string {
	if !bytes.Contains(provenance, []byte(`"cpuset":`)) {
		return ""
	}
	var p struct {
		Container struct {
			Cpuset string `json:"cpuset"`
		} `json:"container"`
	}
	if json.Unmarshal(provenance, &p) != nil {
		return ""
	}
	return p.Container.Cpuset
}

// runSeed is the seed a run was given by its batch's seed list (D159), as
// its record says, or nil.
func runSeed(provenance json.RawMessage) *int {
	if !bytes.Contains(provenance, []byte(`"seed":`)) {
		return nil
	}
	var p struct {
		Seed *int `json:"seed"`
	}
	if json.Unmarshal(provenance, &p) != nil {
		return nil
	}
	return p.Seed
}

type apiError struct {
	Error string `json:"error"`
	// Gate names the gate that refused, when one did (090 §3).
	Gate string `json:"gate,omitempty"`
}

// gateRefusal is an error that a gate caused: the answer names the gate.
type gateRefusal struct {
	gate, msg string
}

func (g gateRefusal) Error() string { return g.msg }

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, status int, format string, args ...any) {
	reply(w, status, apiError{Error: fmt.Sprintf(format, args...)})
}

// Handler returns the API.
//
// Reading needs no token when the request comes from this host; everything
// that changes something needs it always.
func (d *Daemon) Handler() http.Handler {
	d.init()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/status", d.handleStatus)
	mux.HandleFunc("GET /v1/config", d.handleConfig)
	mux.HandleFunc("POST /v1/config/reload", d.handleConfigReload)
	mux.HandleFunc("GET /v1/runs", d.handleRuns)
	mux.HandleFunc("POST /v1/runs", d.handleStart)
	mux.HandleFunc("GET /v1/runs/{id}", d.handleRun)
	mux.HandleFunc("GET /v1/runs/{id}/stream", d.handleStream)
	mux.HandleFunc("GET /v1/runs/{id}/blobs/{kind}", d.handleBlob)
	mux.HandleFunc("GET /v1/blobs/{hash}", d.handleBlobByHash)
	mux.HandleFunc("GET /v1/runs/{id}/export", d.handleExport)
	mux.HandleFunc("POST /v1/runs/{id}/stop", d.handleStop)
	mux.HandleFunc("POST /v1/runs/{id}/abort", d.handleAbort)
	mux.HandleFunc("POST /v1/runs/{id}/pause", d.handlePause)
	mux.HandleFunc("POST /v1/endpoints/{name}/pause", d.handleEndpointPause)
	mux.HandleFunc("POST /v1/endpoints/{name}/resume", d.handleEndpointResume)
	mux.HandleFunc("GET /v1/endpoints/{name}", d.handleEndpointState)
	mux.HandleFunc("POST /v1/runs/{id}/resume", d.handleResume)
	mux.HandleFunc("GET /v1/compare", d.handleCompare)
	mux.HandleFunc("GET /v1/report/census", d.handleCensus)
	mux.HandleFunc("GET /v1/report/struggle", d.handleStruggle)
	mux.HandleFunc("GET /v1/report/guards", d.handleGuards)
	mux.HandleFunc("GET /v1/heartbeat", d.handleHeartbeat)
	mux.HandleFunc("POST /v1/lanes/{lane}/reserve", d.handleReserve)
	mux.HandleFunc("POST /v1/lanes/{lane}/unreserve", d.handleReserve)
	mux.HandleFunc("GET /v1/basis", d.handleBasis)
	mux.HandleFunc("POST /v1/runs/{id}/invalidate", d.handleInvalidate)
	mux.HandleFunc("POST /v1/runs/{id}/held", d.handleHeld)
	mux.HandleFunc("POST /v1/runs/{id}/identify", d.handleIdentify)
	mux.HandleFunc("GET /v1/runs/{id}/detect", d.handleDetect)
	mux.HandleFunc("GET /v1/detect", d.handleDetectRuns)
	mux.HandleFunc("POST /v1/detect", d.handleDetectRuns)
	mux.HandleFunc("GET /v1/doctor", d.handleDoctor)
	mux.HandleFunc("POST /v1/reanalyse", d.handleReanalyse)
	mux.HandleFunc("GET /v1/reanalyse", func(w http.ResponseWriter, r *http.Request) { reply(w, http.StatusOK, d.reanalyseStatus()) })
	mux.HandleFunc("POST /v1/runs/{id}/retry", d.handleRetry)
	for _, verb := range []string{"drain", "resume", "pause", "quarantine", "abort"} {
		mux.HandleFunc("POST /v1/lanes/{lane}/"+verb, d.handleLane(verb))
	}
	mux.HandleFunc("GET /v1/batches", d.handleBatches)
	mux.HandleFunc("GET /v1/arms", d.handleArms)
	mux.HandleFunc("GET /v1/batches/{batch}", d.handleBatch)
	mux.HandleFunc("GET /v1/lanes/{lane}", d.handleLaneShow)
	mux.HandleFunc("GET /v1/wait/{kind}", d.handleWait)
	mux.HandleFunc("POST /v1/campaigns", d.handleCampaignStart)
	mux.HandleFunc("GET /v1/campaigns", d.handleCampaigns)
	mux.HandleFunc("GET /v1/campaigns/{name}", d.handleCampaign)
	mux.HandleFunc("POST /v1/campaigns/{name}/pause", d.handleCampaignControl("pause"))
	mux.HandleFunc("POST /v1/campaigns/{name}/resume", d.handleCampaignControl("resume"))
	mux.HandleFunc("POST /v1/campaigns/{name}/stop", d.handleCampaignControl("stop"))
	mux.HandleFunc("POST /v1/campaigns/{name}/abort", d.handleCampaignControl("abort"))
	mux.HandleFunc("POST /v1/campaigns/{name}/retry", d.handleCampaignControl("retry"))
	mux.HandleFunc("GET /v1/batches/{batch}/cell", d.handleCell)
	mux.HandleFunc("GET /v1/cohorts", d.handleCohorts)
	mux.HandleFunc("GET /v1/cohorts/{name}", d.handleCohort)
	mux.HandleFunc("POST /v1/batches/{batch}/rescore", d.handleRescore)
	mux.HandleFunc("GET /v1/batches/{batch}/rescore", d.handleRescore)
	mux.HandleFunc("POST /v1/batches/{batch}/pause", d.handleBatchPause)
	mux.HandleFunc("POST /v1/batches/{batch}/resume", d.handleBatchResume)
	mux.HandleFunc("POST /v1/batches/{batch}/stop", d.handleBatchStop)
	mux.HandleFunc("POST /v1/batches/{batch}/abort", d.handleBatchStop)
	mux.HandleFunc("POST /v1/batches/{batch}/retry", d.handleRetry)
	mux.HandleFunc("POST /v1/batches/{batch}/limits", d.handleBatchLimits)
	mux.HandleFunc("POST /v1/drain", func(w http.ResponseWriter, r *http.Request) {
		if dryRun(r) {
			reply(w, http.StatusOK, map[string]bool{"draining": true, "dry_run": true})
			return
		}
		d.Drain()
		reply(w, http.StatusOK, map[string]bool{"draining": true})
	})
	keyed := d.idempotent(mux)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !d.allowed(r) {
			fail(w, http.StatusUnauthorized, "this request needs the API token")
			return
		}
		if r.Method == http.MethodGet || dryRun(r) {
			keyed.ServeHTTP(w, r)
			return
		}
		// Every change is in the log with who asked for it (010 §5).
		rec := &recorder{ResponseWriter: w}
		keyed.ServeHTTP(rec, r)
		d.Log.Info("change", "client", clientOf(r), "method", r.Method, "path", r.URL.Path, "status", rec.status)
	})
}

func (d *Daemon) allowed(r *http.Request) bool {
	given := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if h := d.tokenHash(); h != "" && subtle.ConstantTimeCompare([]byte(config.HashToken(given)), []byte(h)) == 1 {
		return true
	}
	if r.Method != http.MethodGet {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (d *Daemon) handleStatus(w http.ResponseWriter, r *http.Request) {
	st, err := d.status(r.Context())
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	reply(w, http.StatusOK, st)
}

// status is the lanes, what each is doing, and the queue.
func (d *Daemon) status(ctx context.Context) (Status, error) {
	d.mu.Lock()
	st := Status{Version: d.Version, Started: d.started, Draining: d.draining, Heartbeat: d.lastBeat}
	flying := map[string]*flight{}
	for lane, f := range d.flights {
		flying[lane] = f
	}
	rescoring := map[string]rescoreSlot{}
	for lane, s := range d.rescoring {
		rescoring[lane] = s
	}
	d.mu.Unlock()
	cs := d.configState()
	st.Config = &cs
	states, err := d.State.LaneStates(ctx)
	if err != nil {
		return st, err
	}
	stored := map[string]store.LaneState{}
	for _, ls := range states {
		stored[ls.Lane] = ls
	}
	// A lane taken out of the configuration while it runs is shown until
	// its run ends; it starts nothing more.
	names := d.Local.LaneNames()
	for n := range flying {
		if !slices.Contains(names, n) {
			names = append(names, n)
		}
	}
	sort.Strings(names)
	for _, n := range names {
		ls := LaneStatus{Lane: n, State: "idle"}
		if l := d.Local.Lane(n); l != nil {
			ls.Host, ls.Endpoints = l.Host, l.Endpoints
		} else {
			ls.Removed = true
		}
		if s, ok := stored[n]; ok && s.State != "" {
			ls.State = s.State
			var det laneDetail
			if s.State == "waiting" && json.Unmarshal(s.Detail, &det) == nil {
				ls.RunID, ls.Arm, ls.Task, ls.Waiting = s.RunID, det.Item.Arm, det.Item.Task, det.Waiting
			}
		}
		if s, ok := rescoring[n]; ok {
			// The run's oracle, again, for its cell's rescore (D121).
			ls.State, ls.RunID, ls.Task = "rescoring", s.run, "rescore of "+s.batch
		}
		if f := flying[n]; f != nil {
			ls.State, ls.RunID, ls.Arm, ls.Task, ls.Since = "running", f.runID, f.item.Arm, f.item.Task, f.started
			if held, _ := f.holding(); held {
				ls.State = "paused"
			}
		}
		d.mu.Lock()
		_, ls.Drained = d.ctl.Drained[n]
		d.mu.Unlock()
		if ls.Drained && flying[n] == nil {
			ls.State, ls.RunID, ls.Arm, ls.Task, ls.Waiting = "drained", "", "", "", ""
		}
		d.mu.Lock()
		q, quarantined := d.ctl.Quarantined[n]
		if r, ok := d.ctl.Reserved[n]; ok && time.Now().Before(r.Until) {
			ls.Reserved = &r
		}
		d.mu.Unlock()
		if quarantined {
			ls.Quarantined = q.Reason
			if flying[n] == nil {
				ls.State = "quarantined"
			}
		}
		st.Lanes = append(st.Lanes, ls)
	}
	queue, err := d.State.Queue(ctx)
	if err != nil {
		return st, err
	}
	st.Queue = []QueueEntry{}
	for _, it := range queue {
		f := flying[it.Lane]
		e := QueueEntry{RunID: it.RunID, Batch: it.Batch, Arm: it.Arm, Task: it.Task, Lane: it.Lane,
			EnqueuedAt: it.EnqueuedAt, Running: f != nil && f.runID == it.RunID}
		d.mu.Lock()
		if !e.Running {
			e.Stopped = d.stopped(it)
			if e.Stopped == "" {
				e.Stopped = d.atCapacity[it.RunID]
			}
		}
		e.RetryOf = d.ctl.Retries[it.RunID]
		d.mu.Unlock()
		st.Queue = append(st.Queue, e)
	}
	st.Endpoints = d.pausedEndpoints()
	return st, nil
}

func (d *Daemon) handleStart(w http.ResponseWriter, r *http.Request) {
	var req StartRequest
	dec := json.NewDecoder(io.LimitReader(r.Body, 1<<20))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		fail(w, http.StatusBadRequest, "the request is not understood: %v", err)
		return
	}
	req.Client = clientOf(r)
	resp, code, err := d.start(r.Context(), req)
	var g gateRefusal
	if errors.As(err, &g) {
		reply(w, code, apiError{Error: g.msg, Gate: g.gate})
		return
	}
	if err != nil {
		fail(w, code, "%v", err)
		return
	}
	// `cell run` names its suite in a header, which an older daemon
	// ignores, so `cell ls` can tell a cell from another batch.
	if c := strings.TrimSpace(r.Header.Get("Automaticum-Cell")); c != "" && !resp.DryRun && resp.Batch != "" {
		d.mu.Lock()
		if d.ctl.CellBatches[resp.Batch] == "" {
			d.ctl.CellBatches[resp.Batch] = c
			if err := d.saveControl(); err != nil {
				d.Log.Error("the control file: a cell's mark was not kept", "error", err)
			}
		}
		d.mu.Unlock()
	}
	reply(w, code, resp)
}

// maxSeed is the largest seed a seed list may give: the range of a signed
// 32-bit number, well below llama.cpp's 0xFFFFFFFF ("a random seed"), so
// that no server reads a listed seed as "pick one".
const maxSeed = 1<<31 - 1

// start queues the runs a StartRequest asks for, or says what it would
// queue. The status says how it went: 200 for a dry run or a repeated key,
// 202 when runs were queued; with an error, what the error means.
func (d *Daemon) start(ctx context.Context, req StartRequest) (StartResponse, int, error) {
	var resp StartResponse
	if len(req.Seeds) > 0 {
		if req.Count != 0 && req.Count != len(req.Seeds) {
			return resp, http.StatusBadRequest, fmt.Errorf("%d runs of each arm on each task but %d seeds: the seed list gives each round its seed (D159)", req.Count, len(req.Seeds))
		}
		req.Count = len(req.Seeds)
		seen := map[int]bool{}
		for _, s := range req.Seeds {
			if s < 0 || s > maxSeed {
				return resp, http.StatusBadRequest, fmt.Errorf("seed %d is not between 0 and %d", s, maxSeed)
			}
			if seen[s] {
				return resp, http.StatusBadRequest, fmt.Errorf("seed %d is named twice", s)
			}
			seen[s] = true
		}
	}
	if req.Count == 0 {
		req.Count = 1
	}
	names := req.Arms
	if req.Arm != "" {
		names = append([]string{req.Arm}, names...)
	}
	if req.Order == "" {
		req.Order = "interleaved"
	}
	d.mu.Lock()
	err := d.checkCohort(req.Cohort, req.DeclaredVariable)
	d.mu.Unlock()
	if err != nil {
		return resp, http.StatusUnprocessableEntity, err
	}
	taskNames := req.Tasks
	if req.Task != "" {
		taskNames = append([]string{req.Task}, taskNames...)
	}
	if len(req.Suites) > 0 {
		all, err := task.LoadAll(d.taskRoots())
		if err != nil {
			return resp, http.StatusUnprocessableEntity, err
		}
		for _, s := range req.Suites {
			n := 0
			for _, t := range all {
				if t.Suite != s {
					continue
				}
				n++
				if !slices.Contains(taskNames, t.Name()) {
					taskNames = append(taskNames, t.Name())
				}
			}
			if n == 0 {
				return resp, http.StatusUnprocessableEntity, fmt.Errorf("suite %q has no tasks", s)
			}
		}
	}
	if len(names) == 0 || len(taskNames) == 0 || req.Count < 1 || req.Count*len(names)*len(taskNames) > 1000 {
		return resp, http.StatusBadRequest, fmt.Errorf("a run needs an arm, a task and at most 1000 runs in all")
	}
	if req.Order != "interleaved" && req.Order != "blocks" {
		return resp, http.StatusBadRequest, fmt.Errorf("the order is \"interleaved\" or \"blocks\", not %q", req.Order)
	}
	if err := req.Limits.Check(); err != nil {
		return resp, http.StatusBadRequest, err
	}
	d.mu.Lock()
	draining := d.draining
	d.mu.Unlock()
	if draining && !req.DryRun {
		return resp, http.StatusConflict, fmt.Errorf("the daemon is draining and takes no new runs")
	}
	var tks []*task.Task
	for _, name := range taskNames {
		t, err := task.Find(d.taskRoots(), name)
		if err != nil {
			return resp, http.StatusUnprocessableEntity, err
		}
		if slices.ContainsFunc(tks, func(x *task.Task) bool { return x.Name() == t.Name() }) {
			return resp, http.StatusBadRequest, fmt.Errorf("task %s is named twice", t.Name())
		}
		tks = append(tks, t)
	}
	tk := tks[0]
	var cellLanes []string
	if req.Cell != nil {
		var code int
		var err error
		if cellLanes, code, err = d.startCell(ctx, &req, names); err != nil {
			return resp, code, err
		}
	}
	var arm *config.Arm
	var arms []*config.Arm
	lane, ids := "", map[string]string{}
	for _, name := range names {
		a, err := config.LoadArm(d.Local.ArmsDir(), name)
		if err != nil {
			return resp, http.StatusUnprocessableEntity, err
		}
		if a.Template {
			return resp, http.StatusUnprocessableEntity, fmt.Errorf("%s is a template, not an arm", name)
		}
		var l string
		if req.Cell != nil {
			c := req.Cell
			if err := a.ForCell(cellEndpointName("k-"+req.Key), c.Kind, c.ServedModel, c.CallerValues); err != nil {
				return resp, http.StatusUnprocessableEntity, err
			}
			l = cellLanes[0]
		} else {
			if d.Local.Endpoint(a.Endpoint) == nil {
				return resp, http.StatusUnprocessableEntity, fmt.Errorf("arm %s names endpoint %q, which this installation does not have", name, a.Endpoint)
			}
			requires := append([]string(nil), a.Requires...)
			for _, t := range tks {
				requires = append(requires, t.Requires...)
			}
			if l, err = d.laneFor(a, req.Lane, requires); err != nil {
				return resp, http.StatusUnprocessableEntity, err
			}
		}
		// The arms of one batch alternate on one lane: on two lanes the
		// difference between the lanes would land on the arms.
		if lane != "" && l != lane {
			return resp, http.StatusUnprocessableEntity, fmt.Errorf("arm %s would run on lane %s and %s on lane %s; name one lane both may use", names[0], lane, name, l)
		}
		if _, twice := ids[name]; twice {
			return resp, http.StatusBadRequest, fmt.Errorf("arm %s is named twice", name)
		}
		if len(req.Seeds) > 0 && a.Sampler.Seed != nil {
			return resp, http.StatusUnprocessableEntity, fmt.Errorf("arm %s states sampler.seed = %d; a batch's seed list would replace it (D159)", name, *a.Sampler.Seed)
		}
		if arm == nil {
			arm = a
		}
		arms = append(arms, a)
		lane, ids[name] = l, a.ID
	}
	// What would be refused whenever it started is refused now, dry run or
	// not, rather than queued only to be skipped.
	if d.Static != nil {
		var refused []string
		first := ""
		for _, a := range arms {
			for _, t := range tks {
				if w := gate.Worst(d.Static(ctx, a, t, LaneImage(t.Layers))); w != nil && w.Status == gate.Refuse {
					refused = append(refused, fmt.Sprintf("%s on %s: gate %s: %s", a.Name, t.Name(), w.Gate, w.Detail))
					if first == "" {
						first = w.Gate
					}
				}
			}
		}
		if len(refused) > 0 {
			return resp, http.StatusUnprocessableEntity, gateRefusal{gate: first, msg: "nothing was queued: " + strings.Join(refused, "; ")}
		}
	}
	resp = StartResponse{Lane: lane, Lanes: cellLanes, ArmID: arm.ID, Task: tk.Name(), Image: LaneImage(tk.Layers), DryRun: req.DryRun}
	if len(tks) > 1 {
		// Each task runs in its own lane image; one image would describe
		// the first task only.
		resp.Task, resp.Image, resp.Images = "", "", map[string]string{}
		for _, t := range tks {
			resp.Images[t.Name()] = LaneImage(t.Layers)
		}
	}
	if len(names) > 1 {
		resp.ArmIDs = ids
	}
	now := time.Now()
	resp.Batch = "b" + run.NewID(now)
	if req.Key != "" {
		// The key names the batch, so a repeated command finds it.
		resp.Batch = "k-" + req.Key
		var ids []string
		queue, err := d.State.Queue(ctx)
		if err != nil {
			return resp, http.StatusInternalServerError, err
		}
		for _, it := range queue {
			if it.Batch == resp.Batch {
				ids = append(ids, it.RunID)
			}
		}
		runs, err := d.State.ListRuns(ctx, store.RunFilter{Batch: resp.Batch})
		if err != nil {
			return resp, http.StatusInternalServerError, err
		}
		for _, r := range runs {
			ids = append(ids, r.ID)
		}
		if len(ids) > 0 {
			sort.Strings(ids)
			resp.RunIDs, resp.Repeated = dedupe(ids), true
			return resp, http.StatusOK, nil
		}
	}
	if req.Cell == nil && !req.NoPreflight {
		warnings, err := d.preflight(ctx, lane, arms, tk)
		if err != nil {
			return resp, http.StatusUnprocessableEntity, err
		}
		resp.Warnings = warnings
	}
	// An arm that states its own output cap or thinking budget is
	// queued, but said so every time (D165), preflight or not.
	for _, a := range arms {
		for _, o := range a.Overrides() {
			resp.Warnings = append(resp.Warnings, "arm "+a.Name+": "+o)
		}
	}
	// The arm of each run, in the order they are queued.
	var order []string
	if req.Order == "blocks" {
		for _, name := range names {
			for range req.Count {
				order = append(order, name)
			}
		}
	} else {
		for range req.Count {
			order = append(order, names...)
		}
	}
	if len(names) > 1 {
		resp.Order = order
	}
	// Each round of arms runs on each task in turn.
	type slot struct {
		arm, task string
		round     int
	}
	var slots []slot
	if req.Order == "blocks" {
		for _, name := range names {
			for k := range req.Count {
				for _, t := range tks {
					slots = append(slots, slot{name, t.Name(), k})
				}
			}
		}
	} else {
		for k := range req.Count {
			for _, t := range tks {
				for _, name := range names {
					slots = append(slots, slot{name, t.Name(), k})
				}
			}
		}
	}
	if len(tks) > 1 {
		resp.Tasks = make([]string, len(slots))
		for i, sl := range slots {
			resp.Tasks[i] = sl.task
		}
		resp.Order = nil
		if len(names) > 1 {
			for _, sl := range slots {
				resp.Order = append(resp.Order, sl.arm)
			}
		}
	}
	items := make([]store.QueueItem, len(slots))
	// Ids sort by time; the runs of one command share a stem, and the
	// suffix keeps them in the order they were queued.
	stem := run.NewID(now)
	for i := range items {
		id := stem
		if len(items) > 1 {
			id = fmt.Sprintf("%s-%03d", stem, i+1)
		}
		l := lane
		if len(cellLanes) > 0 {
			// A cell's runs go to its lanes in turn.
			l = cellLanes[i%len(cellLanes)]
		}
		items[i] = store.QueueItem{RunID: id, Batch: resp.Batch, Arm: slots[i].arm, Task: slots[i].task, Lane: l, EnqueuedAt: now}
		resp.RunIDs = append(resp.RunIDs, id)
		if len(req.Seeds) > 0 {
			resp.Seeds = append(resp.Seeds, req.Seeds[slots[i].round])
		}
	}
	if req.DryRun {
		return resp, http.StatusOK, nil
	}
	if req.Cell != nil {
		// The cell's endpoint is kept with the control state, so a
		// restarted daemon still knows where its runs go.
		d.mu.Lock()
		err := d.addCell(resp.Batch, req.Cell)
		if err == nil {
			d.ctl.Cells[resp.Batch] = req.Cell
			err = d.saveControl()
		}
		d.mu.Unlock()
		if err != nil {
			return resp, http.StatusInternalServerError, err
		}
	}
	if req.CaptureRequests || req.Heldout || !req.Limits.Empty() || req.Priority != 0 || req.Cohort != "" || req.Client != "" || len(req.Seeds) > 0 {
		// Kept with the control state, so a restarted daemon still knows.
		d.mu.Lock()
		if req.CaptureRequests {
			d.ctl.Capture[resp.Batch] = true
		}
		if req.Heldout {
			d.ctl.Heldout[resp.Batch] = true
		}
		for i, id := range resp.RunIDs {
			if len(resp.Seeds) > 0 {
				d.ctl.Seeds[id] = resp.Seeds[i]
			}
		}
		if !req.Limits.Empty() {
			d.ctl.Limits[resp.Batch] = req.Limits
		}
		if req.Priority != 0 {
			d.ctl.Priority[resp.Batch] = req.Priority
		}
		if req.Cohort != "" {
			d.addToCohort(req.Cohort, req.DeclaredVariable, resp.Batch)
		}
		if req.Client != "" {
			d.ctl.StartedBy[resp.Batch] = req.Client
		}
		err := d.saveControl()
		d.mu.Unlock()
		if err != nil {
			return resp, http.StatusInternalServerError, err
		}
	}
	if err := d.State.Enqueue(ctx, items); err != nil {
		return resp, http.StatusInternalServerError, err
	}
	d.poke()
	return resp, http.StatusAccepted, nil
}

func dedupe(sorted []string) []string {
	out := sorted[:0]
	for i, s := range sorted {
		if i == 0 || s != sorted[i-1] {
			out = append(out, s)
		}
	}
	return out
}

// maxRunList is the most runs one list returns.
const maxRunList = 10000

func (d *Daemon) handleRuns(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	q := r.URL.Query()
	f := store.RunFilter{Suite: q.Get("suite"), TaskID: q.Get("task"), ArmID: q.Get("arm_id"), ArmName: q.Get("arm"), Model: q.Get("model"), Batch: q.Get("batch"), Lane: q.Get("lane"), Verdict: store.Verdict(strings.ToUpper(q.Get("verdict")))}
	// A task is named as everywhere else, "suite/task"; the store keeps
	// the two apart. A bare task id still matches it in every suite.
	if suite, id, ok := strings.Cut(f.TaskID, "/"); ok {
		if f.Suite != "" && f.Suite != suite {
			fail(w, http.StatusBadRequest, "task %s is not of suite %s", f.TaskID, f.Suite)
			return
		}
		f.Suite, f.TaskID = suite, id
	}
	if f.Verdict != "" && !f.Verdict.Valid() {
		fail(w, http.StatusBadRequest, "%q is not a verdict", q.Get("verdict"))
		return
	}
	if v := q.Get("imported"); v != "" {
		b := v == "true"
		f.Imported = &b
	}
	f.Newest = true
	f.Limit = 50
	if l := q.Get("limit"); l != "" {
		// A limit out of range is refused: it was once replaced by the
		// default without a word, so "--limit 100000" listed 50 (bug-078).
		v, err := strconv.Atoi(l)
		if err != nil || v < 1 || v > maxRunList {
			fail(w, http.StatusBadRequest, "limit %q: give a number from 1 to %d", l, maxRunList)
			return
		}
		f.Limit = v
	}
	state := q.Get("state")
	switch state {
	case "", "queued", "running", "finished":
	default:
		fail(w, http.StatusBadRequest, "state %q: give queued, running or finished", state)
		return
	}
	out := []RunView{}
	// What has not finished comes first. It has no record yet: its arm is
	// the one it started with, or, while it waits, the one it would start
	// with now, so an arm or a model finds it as it finds a finished run.
	// Only a verdict or an import is something it cannot have.
	if f.Verdict == "" && f.Imported == nil && state != "finished" {
		queue, err := d.State.Queue(ctx)
		if err != nil {
			fail(w, http.StatusInternalServerError, "%v", err)
			return
		}
		arms := armCache{}
		for i := len(queue) - 1; i >= 0; i-- {
			it := queue[i]
			suite, id, _ := strings.Cut(it.Task, "/")
			if f.Batch != "" && it.Batch != f.Batch || f.Lane != "" && it.Lane != f.Lane || f.Suite != "" && suite != f.Suite || f.TaskID != "" && id != f.TaskID {
				continue
			}
			v := d.queuedArmView(it, arms)
			if f.ArmID != "" && v.ArmID != f.ArmID || f.ArmName != "" && v.Arm != f.ArmName || f.Model != "" && v.Model != f.Model || state != "" && v.State != state {
				continue
			}
			out = append(out, v)
		}
	}
	if state == "queued" || state == "running" {
		if len(out) > f.Limit {
			out = out[:f.Limit]
		}
		reply(w, http.StatusOK, out)
		return
	}
	runs, err := d.State.ListRuns(ctx, f)
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	// A run is written before it is taken off the queue: in both, it is
	// finished.
	written := map[string]bool{}
	for i := range runs {
		written[runs[i].ID] = true
	}
	kept := out[:0]
	for _, v := range out {
		if !written[v.ID] {
			kept = append(kept, v)
		}
	}
	out = kept
	for i := range runs {
		out = append(out, view(&runs[i], false))
	}
	reply(w, http.StatusOK, out)
}

func (d *Daemon) queuedView(it store.QueueItem) RunView {
	v := RunView{ID: it.RunID, State: "queued", Batch: it.Batch, Task: it.Task, Arm: it.Arm, Lane: it.Lane}
	if f := d.flight(it.RunID); f != nil {
		v.State, v.StartedAt = "running", f.started
		held, since, pausing := f.holdState()
		v.Held, v.Pausing = held, pausing
		if held {
			s := since.UTC()
			v.HeldSince = &s
		}
	}
	return v
}

func (d *Daemon) handleRun(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	rec, err := d.State.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		queue, qerr := d.State.Queue(ctx)
		if qerr != nil {
			fail(w, http.StatusInternalServerError, "%v", qerr)
			return
		}
		for _, it := range queue {
			if it.RunID == id {
				v := d.queuedArmView(it, armCache{})
				d.retryLinks(&v)
				reply(w, http.StatusOK, v)
				return
			}
		}
		fail(w, http.StatusNotFound, "there is no run %s", id)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	v, err := d.fullView(ctx, rec)
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	reply(w, http.StatusOK, v)
}

// fullView is a finished run as `run show` sees it: the record, its blobs,
// metrics and findings, and the settings that were in effect.
func (d *Daemon) fullView(ctx context.Context, rec *store.Run) (RunView, error) {
	v := view(rec, true)
	d.retryLinks(&v)
	v.Baseline = d.armBaseline(rec)
	refs, err := d.State.BlobRefs(ctx, rec.ID)
	if err != nil {
		return v, err
	}
	for _, ref := range refs {
		v.Blobs = append(v.Blobs, BlobView{Kind: ref.Kind, Name: ref.Name, Hash: string(ref.Hash), Size: ref.Size})
	}
	metrics, err := d.State.Metrics(ctx, rec.ID)
	if err != nil {
		return v, err
	}
	for _, m := range metrics {
		v.Metrics = append(v.Metrics, MetricView{Name: m.Name, Value: m.Value})
	}
	findings, err := d.State.Findings(ctx, rec.ID)
	if err != nil {
		return v, err
	}
	for _, f := range findings {
		v.Findings = append(v.Findings, FindingView{Detector: f.Detector, Version: f.DetectorVersion, Severity: f.Severity,
			Turn: f.Turn, Count: f.Count, Evidence: f.Evidence})
	}
	// What was in effect, for a run of this harness with an arm on record.
	var arm config.Arm
	if !rec.Imported && len(rec.Arm) > 0 && json.Unmarshal(rec.Arm, &arm) == nil && arm.Model.Model != "" {
		var prov struct {
			EndpointBefore *struct {
				Parameters string `json:"parameters"`
			} `json:"endpoint_before"`
		}
		json.Unmarshal(rec.Provenance, &prov)
		tag, served := "", 0.0
		if prov.EndpointBefore != nil {
			tag = prov.EndpointBefore.Parameters
		}
		for _, m := range metrics {
			if m.Name == "thinking.budget_tokens.served" {
				served = m.Value
			}
		}
		if prov.EndpointBefore != nil {
			v.Settings = ingest.InEffect(&arm, tag, findings, served)
		}
	}
	return v, nil
}

// handleReanalyse starts deriving metrics, tool calls and findings again
// from what is stored. Verdicts and raw material are not touched. The work
// goes on in the daemon whether or not the caller waits: an old corpus takes
// minutes. One reanalysis runs at a time.
func (d *Daemon) handleReanalyse(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var req ReanalyseRequest
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil && err != io.EOF {
		fail(w, http.StatusBadRequest, "the request is not readable: %v", err)
		return
	}
	if req.Detector != "" && !slices.Contains(ingest.Detectors(), req.Detector) {
		fail(w, http.StatusBadRequest, "there is no detector %q; there are %s", req.Detector, strings.Join(ingest.Detectors(), ", "))
		return
	}
	var ids []string
	if req.Run != "" {
		if _, err := d.State.GetRun(ctx, req.Run); errors.Is(err, store.ErrNotFound) {
			fail(w, http.StatusNotFound, "there is no finished run %s", req.Run)
			return
		}
		ids = []string{req.Run}
	} else {
		f, err := whereFilter(req.Where)
		if err != nil {
			fail(w, http.StatusBadRequest, "%v", err)
			return
		}
		if req.Batch != "" {
			f.Batch = req.Batch
		}
		if !req.Imported {
			f.Imported = new(bool)
		}
		runs, err := d.State.ListRuns(ctx, f)
		if err != nil {
			fail(w, http.StatusInternalServerError, "%v", err)
			return
		}
		for _, rec := range runs {
			if rec.Verdict != store.Skipped {
				ids = append(ids, rec.ID)
			}
		}
	}
	d.mu.Lock()
	if d.reanalysis != nil && d.reanalysis.Running {
		st := *d.reanalysis
		d.mu.Unlock()
		fail(w, http.StatusConflict, "a reanalysis is running: %d of %d runs done", st.Done, st.Total)
		return
	}
	if dryRun(r) {
		d.mu.Unlock()
		reply(w, http.StatusOK, ReanalyseStatus{Request: req, Total: len(ids), DryRun: true})
		return
	}
	job := &ReanalyseStatus{Running: true, Request: req, Total: len(ids), Started: time.Now().UTC()}
	d.reanalysis = job
	d.mu.Unlock()
	go d.reanalyse(job, ids)
	reply(w, http.StatusAccepted, d.reanalyseStatus())
}

// reanalyse works through the runs of one reanalysis, a few at a time.
func (d *Daemon) reanalyse(job *ReanalyseStatus, ids []string) {
	ctx := context.Background()
	next := make(chan string)
	var wg sync.WaitGroup
	for range min(4, max(1, len(ids))) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range next {
				before := d.firings(ctx, id, job.Request.Detector)
				_, err := ingest.Run(ctx, d.State, d.Blobs, id, d.thresholds())
				after := d.firings(ctx, id, job.Request.Detector)
				d.mu.Lock()
				job.Done++
				if err == nil && job.Request.Detector != "" && before != after {
					if job.Changed == nil {
						job.Changed = map[string]string{}
					}
					job.Changed[id] = fmt.Sprintf("%d → %d", before, after)
				}
				if err != nil {
					if job.Failed == nil {
						job.Failed = map[string]string{}
					}
					job.Failed[id] = err.Error()
				}
				d.mu.Unlock()
			}
		}()
	}
	for _, id := range ids {
		next <- id
	}
	close(next)
	wg.Wait()
	d.mu.Lock()
	job.Running, job.Ended = false, time.Now().UTC()
	failed := len(job.Failed)
	d.mu.Unlock()
	if d.Log != nil {
		d.Log.Info("reanalysis ended", "runs", len(ids), "failed", failed, "took", job.Ended.Sub(job.Started).Round(time.Second).String())
	}
}

// firings counts a detector's firings on a run; no detector, none.
func (d *Daemon) firings(ctx context.Context, id, detector string) int {
	if detector == "" {
		return 0
	}
	fs, err := d.State.Findings(ctx, id)
	if err != nil {
		return -1
	}
	n := 0
	for _, f := range fs {
		if f.Detector == detector {
			n += max(1, f.Count)
		}
	}
	return n
}

// whereFilter reads "key=value,key=value" into a run filter.
func whereFilter(where string) (store.RunFilter, error) {
	var f store.RunFilter
	for _, part := range strings.Split(where, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || v == "" {
			return f, fmt.Errorf("--where: %q is not key=value", part)
		}
		switch k {
		case "suite":
			f.Suite = v
		case "task":
			if suite, id, ok := strings.Cut(v, "/"); ok {
				f.Suite, f.TaskID = suite, id
			} else {
				f.TaskID = v
			}
		case "arm_id":
			f.ArmID = v
		case "arm":
			f.ArmName = v
		case "model":
			f.Model = v
		case "verdict":
			f.Verdict = store.Verdict(strings.ToUpper(v))
			if !f.Verdict.Valid() {
				return f, fmt.Errorf("--where: %q is not a verdict", v)
			}
		case "lane":
			f.Lane = v
		case "batch":
			f.Batch = v
		case "since", "until":
			t, err := time.Parse("2006-01-02", v)
			if err != nil {
				if t, err = time.Parse(time.RFC3339, v); err != nil {
					return f, fmt.Errorf("--where: %s is a date (2026-11-01) or a time (RFC 3339), not %q", k, v)
				}
			}
			if k == "since" {
				f.Since = t
			} else {
				f.Until = t
			}
		default:
			return f, fmt.Errorf("--where: there is no field %q; there are suite, task, arm, arm_id, model, verdict, lane, batch, since, until", k)
		}
	}
	return f, nil
}

// reanalyseStatus is a copy of the reanalysis's state, safe to send.
func (d *Daemon) reanalyseStatus() ReanalyseStatus {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.reanalysis == nil {
		return ReanalyseStatus{}
	}
	st := *d.reanalysis
	st.Failed = maps.Clone(st.Failed)
	st.Changed = maps.Clone(st.Changed)
	return st
}

// handleDoctor asks every gate now, without starting a run: for every lane,
// every arm whose endpoint the lane may use, on every task. The query may
// narrow it to one lane, arm or task.
func (d *Daemon) handleDoctor(w http.ResponseWriter, r *http.Request) {
	if d.Gates == nil {
		fail(w, http.StatusServiceUnavailable, "this daemon asks no gates")
		return
	}
	q := r.URL.Query()
	arms, err := config.LoadArms(d.Local.ArmsDir())
	if err != nil {
		fail(w, http.StatusInternalServerError, "the arms cannot be read: %v", err)
		return
	}
	tasks, err := task.LoadAll(d.taskRoots())
	if err != nil {
		fail(w, http.StatusInternalServerError, "the tasks cannot be read: %v", err)
		return
	}
	var names []string
	lanes := d.Local.LaneNames()
	for n := range arms {
		names = append(names, n)
	}
	sort.Strings(names)
	out := []DoctorEntry{}
	for _, lane := range lanes {
		l := d.Local.Lane(lane)
		if v := q.Get("lane"); v != "" && v != lane || l == nil {
			continue
		}
		for _, name := range names {
			a := arms[name]
			// Without a question about one arm, a lane is asked about the
			// arms it could run.
			if v := q.Get("arm"); v != "" && v != name || v == "" && !slices.Contains(l.Endpoints, a.Endpoint) {
				continue
			}
			for _, tk := range tasks {
				if v := q.Get("task"); v != "" && v != tk.Name() && v != tk.ID {
					continue
				}
				out = append(out, DoctorEntry{Lane: lane, Arm: name, Task: tk.Name(),
					Gates: d.Gates(r.Context(), lane, a, tk, LaneImage(tk.Layers))})
			}
		}
	}
	reply(w, http.StatusOK, out)
}

// handleDetect runs the detector library over one run's stored stream.
func (d *Daemon) handleDetect(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	rec, err := d.State.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "there is no finished run %s", id)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	refs, err := d.State.BlobRefs(ctx, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	ev := &ingest.Events{Notices: map[string]int{}}
	for _, ref := range refs {
		if ref.Kind != "events" {
			continue
		}
		rd, _, err := d.Blobs.Reader(ctx, ref.Hash)
		if err == nil {
			err = ev.Read(rd)
			rd.Close()
		}
		if err != nil {
			fail(w, http.StatusInternalServerError, "the event stream of %s: %v", id, err)
			return
		}
	}
	v := DetectView{Run: id, Version: detect.Version, Blocks: len(ev.Blocks), Calls: len(ev.Calls),
		Hits: []BlockHit{}, Repeated: detect.RepeatedCalls(ev.Calls, d.thresholds().Int(detect.ThCallsSoft))}
	opt := ingest.DetectOptions(rec)
	opt.T = d.thresholds()
	given := ev.Given.String()
	for _, b := range ev.Blocks {
		bo := opt
		if b.GivenTo > 0 && b.GivenTo <= len(given) && opt.Rules == detect.Rules258 {
			bo.Given = strings.TrimPrefix(opt.Given+"\n"+given[:b.GivenTo], "\n")
		}
		for _, h := range detect.Block(b.Text, bo) {
			v.Hits = append(v.Hits, BlockHit{Turn: b.Turn, Channel: b.Kind, Chars: len([]rune(b.Text)), Hit: h})
		}
	}
	reply(w, http.StatusOK, v)
}

// handleStream sends what a run in flight prints, as server-sent events:
// first what is held, then every line as it arrives, then an "end" event.
func (d *Daemon) handleStream(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	f := d.flight(id)
	if f == nil {
		if _, err := d.State.GetRun(r.Context(), id); err == nil {
			fail(w, http.StatusGone, "run %s has finished; read its events with `automaticum logs %s`", id, id)
			return
		}
		fail(w, http.StatusNotFound, "run %s is not in flight", id)
		return
	}
	fl, ok := w.(http.Flusher)
	if !ok {
		fail(w, http.StatusInternalServerError, "this connection cannot stream")
		return
	}
	held, ch := f.subscribe()
	defer f.unsubscribe(ch)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	send := func(line []byte) {
		// A line is one JSON object and holds no newline.
		w.Write([]byte("data: "))
		w.Write(line)
		w.Write([]byte("\n\n"))
	}
	for _, line := range held {
		send(line)
	}
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case line, open := <-ch:
			if !open {
				io.WriteString(w, "event: end\ndata: {}\n\n")
				fl.Flush()
				return
			}
			send(line)
			fl.Flush()
		}
	}
}

func (d *Daemon) handleBlob(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id, kind, name := r.PathValue("id"), r.PathValue("kind"), r.URL.Query().Get("name")
	if d.serveLiveBlob(w, id, kind, name) {
		return
	}
	refs, err := d.State.BlobRefs(ctx, id)
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	for _, ref := range refs {
		if ref.Kind != kind || (name != "" && ref.Name != name) {
			continue
		}
		rd, _, err := d.Blobs.Reader(ctx, ref.Hash)
		if err != nil {
			fail(w, http.StatusInternalServerError, "%v", err)
			return
		}
		defer rd.Close()
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("X-Automaticum-Blob", string(ref.Hash))
		io.Copy(w, rd)
		return
	}
	fail(w, http.StatusNotFound, "run %s has no %s", id, kind)
}

// handleStop takes a queued run off the queue. A run in flight is not
// stopped this way: it is let finish, or aborted.
func (d *Daemon) handleStop(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	if d.flight(id) != nil {
		fail(w, http.StatusConflict, "run %s is in flight; it finishes by itself, or `automaticum run abort %s` ends it", id, id)
		return
	}
	queue, err := d.State.Queue(ctx)
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	for _, it := range queue {
		if it.RunID != id {
			continue
		}
		rec := &store.Run{ID: id, Batch: it.Batch, Lane: it.Lane, Verdict: store.Skipped, VerdictReason: "stopped by the operator before it started",
			StartedAt: time.Now().UTC(), EndedAt: time.Now().UTC(), Provenance: askedProvenance(it)}
		if suite, tid, ok := strings.Cut(it.Task, "/"); ok {
			rec.Suite, rec.TaskID = suite, tid
		}
		if dryRun(r) {
			v := view(rec, false)
			v.DryRun = true
			reply(w, http.StatusOK, v)
			return
		}
		if err := d.State.UpsertRun(ctx, rec); err != nil {
			fail(w, http.StatusInternalServerError, "%v", err)
			return
		}
		if err := d.State.Unqueue(ctx, id); err != nil {
			fail(w, http.StatusInternalServerError, "%v", err)
			return
		}
		reply(w, http.StatusOK, view(rec, false))
		return
	}
	fail(w, http.StatusNotFound, "run %s is not queued", id)
}

func (d *Daemon) handleAbort(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	f := d.flight(id)
	if f == nil {
		fail(w, http.StatusNotFound, "run %s is not in flight", id)
		return
	}
	started := f.started.UTC()
	const lost = "its work is lost; `automaticum run pause` keeps a run and frees its endpoint"
	if dryRun(r) {
		reply(w, http.StatusOK, Done{RunID: id, State: "aborting", DryRun: true, Detail: lost, StartedAt: &started})
		return
	}
	if !d.Abort(id) {
		fail(w, http.StatusNotFound, "run %s is not in flight", id)
		return
	}
	reply(w, http.StatusAccepted, Done{RunID: id, State: "aborting", Detail: lost, StartedAt: &started})
}

// holder is what pausing needs of the runner of runs; *run.Executor is one.
type holder interface {
	Hold(runID string) error
	Release(runID string) error
}

// handlePause holds a run in flight before its next model request and, on
// an Ollama or xOllama endpoint, then asks the server to drop the model, so
// that the device is free for something else (050 §4, D83). The request
// being answered is finished first; that can take minutes, so the answer
// comes at once and the lane's state says when the run is held.
func (d *Daemon) handlePause(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	h, ok := d.Runner.(holder)
	if !ok {
		fail(w, http.StatusNotImplemented, "this daemon cannot hold a run")
		return
	}
	var req struct {
		// KeepModel leaves the model in memory: the run is held, the
		// device is not freed.
		KeepModel bool `json:"keep_model"`
	}
	json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req)
	d.mu.Lock()
	var f *flight
	for _, x := range d.flights {
		if x.runID == id {
			f = x
		}
	}
	d.mu.Unlock()
	if f == nil {
		fail(w, http.StatusNotFound, "run %s is not in flight", id)
		return
	}
	if dryRun(r) {
		detail := "held before its next model request, then the endpoint freed of its model"
		if req.KeepModel {
			detail = "held before its next model request; the model stays loaded"
		}
		if held, _ := f.holding(); held {
			detail = "already held"
		}
		reply(w, http.StatusOK, Done{RunID: id, State: "pausing", DryRun: true, Detail: detail})
		return
	}
	if err := d.holdRun(h, f); err != nil {
		fail(w, http.StatusConflict, "%v", err)
		return
	}
	go d.afterHeld(f, !req.KeepModel)
	reply(w, http.StatusAccepted, Done{RunID: id, State: "pausing"})
}

// afterHeld waits until the runner says the run is held, then frees the
// endpoint of every model when asked to.
func (d *Daemon) afterHeld(f *flight, unload bool) {
	log := d.Log.With("run", f.runID)
	for {
		held, over := f.holding()
		if over {
			return
		}
		if held {
			break
		}
		time.Sleep(500 * time.Millisecond)
	}
	log.Info("run is held between two requests")
	if !unload {
		return
	}
	arm, _, err := d.armFor(f.item.Batch, f.item.Arm)
	if err != nil {
		log.Warn("the run is held, its model stays loaded", "error", err)
		return
	}
	ep := d.Local.Endpoint(arm.Endpoint)
	if ep != nil && ep.Cell {
		// The caller owns a cell's server (065 §2).
		log.Info("the run is held; a cell's endpoint is the caller's and is not asked to drop its model")
		return
	}
	if !run.Ollama(ep) {
		log.Info("the run is held; this kind of endpoint cannot be asked to drop a model")
		return
	}
	key, err := d.Local.APIKey(ep)
	if err == nil {
		hc := d.HTTP
		if hc == nil {
			hc = &http.Client{Timeout: 90 * time.Second}
		}
		var dropped []string
		// No model is kept: the point of a pause is a free device.
		dropped, err = run.Unload(context.Background(), hc, ep, key, "")
		if err == nil {
			log.Info("the endpoint dropped its models for the pause", "models", strings.Join(dropped, ", "))
		}
	}
	if err != nil {
		log.Warn("the run is held, the endpoint did not drop its model", "error", err)
	}
}

// handleResume lets a held run go on. Its next request makes the server
// load the model again; nothing else is needed.
func (d *Daemon) handleResume(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	h, ok := d.Runner.(holder)
	if !ok {
		fail(w, http.StatusNotImplemented, "this daemon cannot hold a run")
		return
	}
	if dryRun(r) {
		f := d.flight(id)
		if f == nil {
			fail(w, http.StatusNotFound, "run %s is not in flight", id)
			return
		}
		detail := "released; its next request loads the model again"
		if held, _ := f.holding(); !held {
			detail = "not held now; a hold asked for is taken back"
		}
		reply(w, http.StatusOK, Done{RunID: id, State: "resuming", DryRun: true, Detail: detail})
		return
	}
	if f := d.flight(id); f != nil {
		if err := d.releaseRun(h, f); err != nil {
			fail(w, http.StatusConflict, "run %s stays held: %v", id, err)
			return
		}
	} else if err := h.Release(id); err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	reply(w, http.StatusAccepted, Done{RunID: id, State: "resuming"})
}

// handleIdentify adds to a finished run's record where and on what it ran,
// when the run did not record it or its model's identity was not stated
// then (D74). The facts come from today's configuration and catalogue, and
// the record says that they were added later. Nothing the run recorded
// itself is changed.
func (d *Daemon) handleIdentify(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	rec, err := d.State.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "there is no finished run %s", id)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	var arm config.Arm
	if rec.Imported || json.Unmarshal(rec.Arm, &arm) != nil || arm.Model.Model == "" {
		fail(w, http.StatusConflict, "run %s is not a run of this harness: its record has no arm to identify", id)
		return
	}
	prov := map[string]json.RawMessage{}
	if err := json.Unmarshal(rec.Provenance, &prov); err != nil {
		fail(w, http.StatusInternalServerError, "the record of run %s cannot be read: %v", id, err)
		return
	}
	var inf *run.Inference
	if raw, ok := prov["inference"]; ok {
		json.Unmarshal(raw, &inf)
	}
	if inf != nil && len(inf.Model.NotStated) == 0 {
		fail(w, http.StatusConflict, "run %s already records where and on what it ran", id)
		return
	}
	models, err := config.LoadModels(d.Local.ModelsDir())
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	stated := models[arm.Model.Model]
	now := time.Now().UTC().Truncate(time.Second)
	if inf != nil {
		// The run recorded the place; only the model's stated identity
		// was missing.
		if len(stated.Missing()) >= len(inf.Model.NotStated) {
			fail(w, http.StatusConflict, "the catalogue states no more of %s than run %s already records", arm.Model.Model, id)
			return
		}
		inf.Model.Stated, inf.Model.NotStated = stated, stated.Missing()
		inf.AddedLater = &run.AddedLater{At: now, Source: "the model's stated identity, from the catalogue"}
	} else {
		endpoint, lane := d.Local.Endpoint(arm.Endpoint), d.Local.Lane(rec.Lane)
		if endpoint == nil || lane == nil {
			fail(w, http.StatusConflict, "the configuration no longer has endpoint %q or lane %q of run %s", arm.Endpoint, rec.Lane, id)
			return
		}
		var before, after *run.Identity
		json.Unmarshal(prov["endpoint_before"], &before)
		json.Unmarshal(prov["endpoint_after"], &after)
		if before == nil {
			fail(w, http.StatusConflict, "run %s never asked its endpoint what it was", id)
			return
		}
		inf = &run.Inference{Endpoint: endpoint.Name, Kind: endpoint.Kind, ServerVersion: before.ServerVersion, Engine: before.Engine,
			Host: endpoint.Host, LaneHost: lane.Host}
		inf.GPU.Declared, inf.GPU.VRAMGB, inf.GPU.Notes = endpoint.Hardware.GPU, endpoint.Hardware.VRAMGB, endpoint.Hardware.Notes
		inf.Model.Tag, inf.Model.Digest = arm.Model.Model, before.Digest
		if run.Ollama(endpoint) {
			stated = run.FillIdentity(stated, arm.Model.Model, before.Weights)
		}
		inf.Model.Stated, inf.Model.NotStated = stated, stated.Missing()
		inf.Model.Server, inf.Model.Weights = before.Details, before.Weights
		if after != nil && after.Loaded != nil && after.Loaded.Size > 0 {
			share := float64(after.Loaded.SizeVRAM) / float64(after.Loaded.Size)
			inf.GPU.Share = &share
			if inf.Engine == "" {
				inf.Engine = after.Engine
			}
		}
		inf.AddedLater = &run.AddedLater{At: now, Source: "today's configuration and catalogue; the server's answers are the run's own"}
	}
	prov["inference"], _ = json.Marshal(inf)
	if dryRun(r) {
		reply(w, http.StatusOK, Done{RunID: id, State: "identified", DryRun: true, Detail: inf.AddedLater.Source})
		return
	}
	if rec.Provenance, err = json.Marshal(prov); err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	if err := d.State.UpsertRun(ctx, rec); err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	if _, err := ingest.Run(ctx, d.State, d.Blobs, id, d.thresholds()); err != nil {
		fail(w, http.StatusInternalServerError, "the record is written, the analysis failed: %v", err)
		return
	}
	reply(w, http.StatusOK, Done{RunID: id, State: "identified"})
}

// handleHeld records that a finished run which ended on the SDK's silence
// ceiling was a held stream, from the server's log an operator read (D136):
// the server's task and the tokens it had decoded. The verdict is decided
// again from the run's record with it, its oracle's answer included, and
// what it was is kept beside it; the run is analysed again.
func (d *Daemon) handleHeld(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	var req struct {
		Task     int64  `json:"task"`
		NDecoded int    `json:"n_decoded"`
		Source   string `json:"source"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil || req.NDecoded <= 0 || strings.TrimSpace(req.Source) == "" {
		fail(w, http.StatusBadRequest, "recording a held stream needs the tokens the server decoded (n_decoded > 0) and where that was read (source)")
		return
	}
	rec, err := d.State.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "there is no finished run %s", id)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	var prov map[string]json.RawMessage
	var end struct {
		Runner *run.End `json:"runner"`
	}
	if json.Unmarshal(rec.Provenance, &prov) != nil || json.Unmarshal(rec.Provenance, &end) != nil || end.Runner == nil {
		fail(w, http.StatusConflict, "run %s has no runner record to read its end from", id)
		return
	}
	h := run.HeldStream(end.Runner.AgentError, nil)
	if h == nil {
		fail(w, http.StatusConflict, "run %s did not end on the SDK's silence ceiling: %q", id, end.Runner.AgentError)
		return
	}
	h.By, h.Source, h.Task, h.Decoded = "server log", strings.TrimSpace(req.Source), req.Task, req.NDecoded
	prov["held_stream"], _ = json.Marshal(h)
	raw, _ := json.Marshal(prov)
	was := *rec
	rec.Provenance = raw
	v, why, ok := run.Redecide(rec)
	if !ok {
		fail(w, http.StatusConflict, "run %s has no answer of its oracle to decide it by", id)
		return
	}
	if v != was.Verdict && rec.PriorVerdict == "" {
		rec.PriorVerdict = was.Verdict
	}
	rec.Verdict, rec.VerdictReason = v, why
	if dryRun(r) {
		out := view(rec, false)
		out.DryRun = true
		reply(w, http.StatusOK, out)
		return
	}
	if err := d.State.UpsertRun(ctx, rec); err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	if _, err := ingest.Run(ctx, d.State, d.Blobs, id, d.thresholds()); err != nil {
		d.Log.Error("the run could not be analysed again", "run", id, "error", err)
	}
	reply(w, http.StatusOK, view(rec, false))
}

// handleInvalidate marks a finished run INVALID. What the verdict was is
// kept beside it.
func (d *Daemon) handleInvalidate(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	id := r.PathValue("id")
	var req struct {
		Reason string `json:"reason"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<20)).Decode(&req); err != nil || strings.TrimSpace(req.Reason) == "" {
		fail(w, http.StatusBadRequest, "marking a run invalid needs a reason")
		return
	}
	rec, err := d.State.GetRun(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		fail(w, http.StatusNotFound, "there is no finished run %s", id)
		return
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	if rec.PriorVerdict == "" {
		rec.PriorVerdict = rec.Verdict
	}
	rec.Verdict, rec.VerdictReason = store.Invalid, "operator: "+strings.TrimSpace(req.Reason)
	if dryRun(r) {
		v := view(rec, false)
		v.DryRun = true
		reply(w, http.StatusOK, v)
		return
	}
	if err := d.State.UpsertRun(ctx, rec); err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return
	}
	reply(w, http.StatusOK, view(rec, false))
}

// preflightGates are the gates that read the endpoint's answer: what they
// refuse, the server refuses as it stands now.
var preflightGates = []string{"model_tag", "template", "sampler", "thinking"}

// preflight asks each arm's endpoint, as it is now, what its runs' gates
// would ask when they start (050 §4.1). A server that answers without the
// arm's model, or that a gate reading its answer refuses, refuses the
// batch: queued, each of its runs would be skipped. A server that does not
// answer at all may be started before the runs are, so it is a warning.
func (d *Daemon) preflight(ctx context.Context, lane string, arms []*config.Arm, tk *task.Task) ([]string, error) {
	hc := &http.Client{Timeout: 15 * time.Second}
	var warnings, refused []string
	first := ""
	for _, a := range arms {
		e := d.Local.Endpoint(a.Endpoint)
		if e == nil {
			continue
		}
		key, err := d.Local.APIKey(e)
		if err != nil {
			return nil, fmt.Errorf("endpoint %s: the credential cannot be read: %w", e.Name, err)
		}
		_, err = run.Probe(ctx, hc, e, key, a.Model.Model)
		var none run.NoAnswer
		switch {
		case errors.As(err, &none):
			warnings = append(warnings, fmt.Sprintf("arm %s: %s now; its gates are asked when each run starts", a.Name, err))
			continue
		case err != nil:
			refused = append(refused, fmt.Sprintf("%s: gate model_tag: %s", a.Name, err))
			if first == "" {
				first = "model_tag"
			}
			continue
		}
		if d.Gates == nil {
			continue
		}
		for _, g := range d.Gates(ctx, lane, a, tk, LaneImage(tk.Layers)) {
			if g.Status == gate.Refuse && slices.Contains(preflightGates, g.Gate) {
				refused = append(refused, fmt.Sprintf("%s: gate %s: %s", a.Name, g.Gate, g.Detail))
				if first == "" {
					first = g.Gate
				}
			}
		}
	}
	if len(refused) > 0 {
		return warnings, gateRefusal{gate: first, msg: "nothing was queued: " + strings.Join(refused, "; ") + " (the endpoint was asked before queueing; --no-preflight queues regardless)"}
	}
	return warnings, nil
}
