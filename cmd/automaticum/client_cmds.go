package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/user"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mann1x/automaticum/internal/config"
	"github.com/mann1x/automaticum/internal/daemon"
	"github.com/mann1x/automaticum/internal/detect"
	"github.com/mann1x/automaticum/internal/gate"
	"github.com/mann1x/automaticum/internal/human"
	"github.com/mann1x/automaticum/internal/ingest"
	"github.com/mann1x/automaticum/internal/run"
	"github.com/mann1x/automaticum/internal/wait"
)

// client talks to the daemon of this installation.
type client struct {
	base, token string
	json        bool
	// key is sent as the Idempotency-Key of a request that changes
	// something.
	key string
	// cell names a cell's suite on the request that starts it.
	cell string
	// name is who is calling, sent with every request (010 §5).
	name string
}

// mutation is what every command that changes something takes (090 §1,
// 050 §4): a dry run, and an idempotency key that makes it safe to repeat.
type mutation struct {
	dry *bool
	key *string
}

func addMutation(fs *flag.FlagSet) mutation {
	return mutation{
		dry: fs.Bool("dry-run", false, "say what would be done; change nothing"),
		key: fs.String("idempotency-key", "", "safe to repeat: the same key gets the first answer back and changes nothing more"),
	}
}

// keyOnly is a mutation for a command whose dry run is a flag of its own.
func keyOnly(fs *flag.FlagSet, dry *bool) mutation {
	return mutation{dry: dry, key: fs.String("idempotency-key", "", "safe to repeat: the same key gets the first answer back and changes nothing more")}
}

// on sets the client's key and gives the path with the dry run asked.
func (m mutation) on(c *client, path string) string {
	c.key = *m.key
	if !*m.dry {
		return path
	}
	if strings.Contains(path, "?") {
		return path + "&dry_run=1"
	}
	return path + "?dry_run=1"
}

// dryNote prefixes what a dry run prints.
func (m mutation) dryNote() string {
	if *m.dry {
		return "dry run, nothing changed: "
	}
	return ""
}

func addClient(fs *flag.FlagSet) (place, func() (*client, error)) {
	p := addPlace(fs)
	name := fs.String("client", "", "your name, recorded with every change you make (default <user>@<host>)")
	return p, func() (*client, error) {
		l, err := p.client()
		if err != nil {
			return nil, err
		}
		// The token is only needed to change something; a command that
		// reads works without the right to read the token file.
		token, _ := l.Token()
		return &client{base: "http://" + l.Daemon.Listen, token: token, json: *p.json, name: clientName(*name)}, nil
	}
}

// clientName is the name given, or <user>@<host> when none is.
func clientName(given string) string {
	if given != "" {
		return given
	}
	who := "someone"
	if u, err := user.Current(); err == nil && u.Username != "" {
		who = u.Username
	}
	if h, err := os.Hostname(); err == nil && h != "" {
		return who + "@" + h
	}
	return who
}

// do sends a request and decodes the answer into out. A refusal comes back
// as an error holding the daemon's own words.
func (c *client) do(ctx context.Context, method, path string, in, out any) error {
	resp, err := c.open(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

func (c *client) open(ctx context.Context, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		b, _ := json.Marshal(in)
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base+path, body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		req.Header.Set("Authorization", "Bearer "+c.token)
	}
	if c.name != "" {
		req.Header.Set(daemon.ClientHeader, c.name)
	}
	if c.key != "" && method != "GET" {
		req.Header.Set("Idempotency-Key", c.key)
	}
	if c.cell != "" && method == "POST" && path == "/v1/runs" {
		req.Header.Set("Automaticum-Cell", c.cell)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, errDown
	}
	if resp.StatusCode >= 400 {
		defer resp.Body.Close()
		e := &apiErr{Status: resp.StatusCode}
		json.NewDecoder(resp.Body).Decode(e)
		if e.Msg == "" {
			e.Msg = resp.Status
		}
		return nil, e
	}
	return resp, nil
}

// errDown is a daemon that does not answer.
var errDown = errors.New("the daemon does not answer; is automaticumd running?")

// apiErr is the daemon's refusal: its words, and the gate that refused when
// one did.
type apiErr struct {
	Status int    `json:"-"`
	Msg    string `json:"error"`
	Gate   string `json:"gate"`
}

func (e *apiErr) Error() string { return e.Msg }

func printJSON(v any) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func ago(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return human.Since(t)
}

func status(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	_, dial := addClient(fs)
	watch := fs.Duration("watch", 0, "show it again every this often (e.g. 5s) until interrupted")
	parse(fs, args)
	c, err := dial()
	if err != nil {
		return err
	}
	if *watch > 0 {
		for {
			if !c.json {
				fmt.Print("\033[H\033[2J")
			}
			if err := statusOnce(ctx, c); err != nil {
				fmt.Fprintln(os.Stderr, "automaticum:", err)
			}
			if !c.json {
				fmt.Printf("\n%s, every %s; ctrl-c ends\n", human.Time(time.Now()), human.Duration(*watch))
			}
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(*watch):
			}
		}
	}
	return statusOnce(ctx, c)
}

// statusOnce prints the lanes, what each does and the queue.
func statusOnce(ctx context.Context, c *client) error {
	var st daemon.Status
	if err := c.do(ctx, "GET", "/v1/status", nil, &st); err != nil {
		return err
	}
	if c.json {
		return printJSON(st)
	}
	state := "up"
	if st.Draining {
		state = "draining"
	}
	fmt.Printf("automaticumd %s, %s for %s\n", st.Version, state, ago(st.Started))
	if h := st.Heartbeat; h != nil {
		fmt.Printf("last heartbeat %s ago: %d running, %d queued; ended in the %s before it: %s\n",
			ago(h.At), h.Running, h.Queued, human.Duration(h.At.Sub(h.Since)), countList(h.Ended))
	}
	if cf := st.Config; cf != nil {
		fmt.Printf("configuration loaded %s ago, %d reloads", ago(cf.Loaded), cf.Reloads)
		if cf.Watching {
			fmt.Print(", watched")
		}
		fmt.Println()
		if l := cf.Last; l != nil && l.Error != "" {
			fmt.Printf("last reload REFUSED %s ago, the configuration in force stays: %s\n", ago(l.At), strings.ReplaceAll(l.Error, "\n", " "))
		}
		if len(cf.Restart) > 0 {
			fmt.Printf("changed, held from the next start only: %s\n", strings.Join(cf.Restart, ", "))
		}
	}
	fmt.Println()
	w := table()
	fmt.Fprintln(w, "LANE\tHOST\tSTATE\tRUN\tARM\tTASK\tFOR")
	for _, l := range st.Lanes {
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", l.Lane, l.Host, l.State, l.RunID, l.Arm, l.Task, ago(l.Since))
	}
	w.Flush()
	for _, l := range st.Lanes {
		if l.Waiting != "" {
			fmt.Printf("\n%s waits: %s\n", l.Lane, l.Waiting)
		}
		if l.Removed {
			fmt.Printf("\n%s is no longer in the configuration: %s finishes, then the lane is gone\n", l.Lane, l.RunID)
		}
		if l.Drained && l.RunID != "" {
			fmt.Printf("\n%s is drained: %s finishes, then nothing else starts\n", l.Lane, l.RunID)
		}
		if l.Quarantined != "" {
			fmt.Printf("\n%s is quarantined: %s\n", l.Lane, l.Quarantined)
		}
		if r := l.Reserved; r != nil {
			fmt.Printf("\n%s is reserved for %s until %s\n", l.Lane, r.For, human.Time(r.Until))
		}
	}
	for _, e := range st.Endpoints {
		held := 0
		for _, r := range e.Runs {
			if r.Held {
				held++
			}
		}
		since := ""
		if e.Since != nil {
			since = " for " + human.Since(*e.Since)
		}
		fmt.Printf("\nendpoint %s is %s%s: nothing starts on it, %d of its %d runs in flight held; `automaticum endpoint resume %s`\n", e.Endpoint, e.State, since, held, len(e.Runs), e.Endpoint)
		if e.Detail != "" {
			fmt.Printf("  %s\n", e.Detail)
		}
	}
	waiting := 0
	for _, q := range st.Queue {
		if !q.Running {
			waiting++
		}
	}
	fmt.Printf("\n%d queued\n", waiting)
	if waiting > 0 {
		w = table()
		fmt.Fprintln(w, "RUN\tARM\tTASK\tLANE\tWAITING\tNOTE")
		for _, q := range st.Queue {
			if !q.Running {
				var note []string
				if q.Stopped != "" {
					note = append(note, q.Stopped)
				}
				if q.RetryOf != "" {
					note = append(note, "retries "+q.RetryOf)
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\n", q.RunID, q.Arm, q.Task, q.Lane, ago(q.EnqueuedAt), strings.Join(note, "; "))
			}
		}
		w.Flush()
	}
	return nil
}

func runStart(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run start", flag.ExitOnError)
	_, dial := addClient(fs)
	var req daemon.StartRequest
	var arms, tasks, suites list
	fs.Var(&arms, "arm", "the arm; given several times, a batch of several arms with -n runs of each")
	fs.StringVar(&req.Order, "order", "", "with several arms or tasks: interleaved (the default, one run of each in turn) or blocks")
	fs.Var(&tasks, "task", "the task; given several times, a batch over several tasks with -n runs of each arm on each")
	fs.Var(&suites, "suite", "every task of a suite, in the batch with any --task; may be given several times")
	fs.StringVar(&req.Lane, "lane", "", "the lane; the first that may use the arm's endpoint when not given")
	fs.IntVar(&req.Count, "n", 1, "how many runs")
	fs.StringVar(&req.Key, "idempotency-key", "", "repeating the command with the same key starts nothing new")
	fs.BoolVar(&req.DryRun, "dry-run", false, "say what would start, start nothing")
	fs.BoolVar(&req.CaptureRequests, "capture-requests", false, "every run saves the model requests and responses as the SDK sent and read them (large; off by default)")
	fs.IntVar(&req.Priority, "priority", 0, "the batch's priority: higher starts first; equal priorities keep the queue's order (D125)")
	fs.BoolVar(&req.Heldout, "heldout", false, "the batch is held out: export conversations passes over its runs unless it is given --heldout (D115)")
	seeds := fs.String("seeds", "", "the batch's seed list (D159), such as 1,2,3 or 1-10: the k-th run of every arm on every task gets the k-th seed, so the arms pair by task and seed in compare; -n is its length; no arm may state sampler.seed")
	fs.BoolVar(&req.NoPreflight, "no-preflight", false, "queue without asking the endpoint first; by default a server that answers without the arm's model, or that the template, sampler or thinking gate refuses, refuses the batch before anything is queued")
	limits := addLimits(fs)
	if rest := parse(fs, args); len(rest) > 0 || len(arms) == 0 || len(tasks)+len(suites) == 0 {
		return errors.New("usage: automaticum run start --arm <arm> [--arm <arm> ...] --task <task> [--task <task> ...] [--suite <suite> ...] [-n 5 | --seeds 1-10] [--order interleaved|blocks] [--lane <lane>] [--wall-s S] [--idle-s S]")
	}
	if *seeds != "" {
		var err error
		if req.Seeds, err = parseSeeds(*seeds); err != nil {
			return err
		}
		// -n left out is the list's length; one given must match it.
		explicit := false
		fs.Visit(func(f *flag.Flag) { explicit = explicit || f.Name == "n" })
		if !explicit {
			req.Count = 0
		}
	}
	req.Arms, req.Tasks, req.Suites = arms, tasks, suites
	req.Limits = limits()
	c, err := dial()
	if err != nil {
		return err
	}
	var resp daemon.StartResponse
	if err := c.do(ctx, "POST", "/v1/runs", req, &resp); err != nil {
		return err
	}
	if c.json {
		return printJSON(resp)
	}
	printStart(resp, arms)
	return nil
}

// printStart says what a start queued, or would.
func printStart(resp daemon.StartResponse, arms []string) {
	for _, w := range resp.Warnings {
		fmt.Printf("warning: %s\n", w)
	}
	what := "queued"
	switch {
	case resp.DryRun:
		what = "would be queued"
	case resp.Repeated:
		what = "already made by this key; nothing new was started"
	}
	if len(resp.Images) == 0 {
		fmt.Printf("%d %s on %s: arm %s, task %s, image %s, batch %s\n", len(resp.RunIDs), what, resp.Lane, strings.Join(arms, ", "), resp.Task, resp.Image, resp.Batch)
	} else {
		fmt.Printf("%d %s on %s: arm %s, %d tasks, batch %s\n", len(resp.RunIDs), what, resp.Lane, strings.Join(arms, ", "), len(resp.Images), resp.Batch)
		names := make([]string, 0, len(resp.Images))
		for n := range resp.Images {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			fmt.Printf("  %-32s %s\n", n, resp.Images[n])
		}
	}
	for i, id := range resp.RunIDs {
		line := id
		if i < len(resp.Order) {
			line += "  " + resp.Order[i]
		}
		if i < len(resp.Tasks) && len(resp.Images) > 0 {
			line += "  " + resp.Tasks[i]
		}
		if i < len(resp.Seeds) {
			line += fmt.Sprintf("  seed %d", resp.Seeds[i])
		}
		fmt.Println(line)
	}
}

// parseSeeds reads a seed list (D159): numbers and ranges such as 3-7,
// separated by commas, in the order given.
func parseSeeds(s string) ([]int, error) {
	var out []int
	for _, part := range strings.Split(s, ",") {
		part = strings.TrimSpace(part)
		lo, hi, isRange := strings.Cut(part, "-")
		a, err := strconv.Atoi(lo)
		if err != nil {
			return nil, fmt.Errorf("--seeds: %q is not a seed or a range such as 1-10", part)
		}
		b := a
		if isRange {
			if b, err = strconv.Atoi(hi); err != nil || b < a {
				return nil, fmt.Errorf("--seeds: %q is not a range such as 1-10", part)
			}
		}
		if b-a >= 1000 || len(out)+b-a+1 > 1000 {
			return nil, fmt.Errorf("--seeds: more than 1000 seeds")
		}
		for v := a; v <= b; v++ {
			out = append(out, v)
		}
	}
	return out, nil
}

func runLs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run ls", flag.ExitOnError)
	p, dial := addClient(fs)
	q := url.Values{}
	batch := fs.String("batch", "", "only this batch")
	verdict := fs.String("verdict", "", "only this verdict")
	taskID := fs.String("task", "", "only this task (suite/task, or a bare task id in any suite)")
	suite := fs.String("suite", "", "only this suite")
	model := fs.String("model", "", "only this model tag")
	arm := fs.String("arm", "", "only this arm, as its file in the checkout is now: runs of an earlier version of it are another arm; a queued run is of the arm it would start with now, a running one of the arm it started with")
	state := fs.String("state", "", "only runs in this state: queued, running or finished")
	armID := fs.String("arm-id", "", "only the arm with this id (in full, as arm show prints it)")
	armName := fs.String("arm-name", "", "only runs started with the arm of this name, whatever its content: every version of it, and never another arm that resolves alike (those share an id)")
	imported := fs.Bool("imported", false, "only runs imported from the old harness")
	limit := fs.Int("limit", 30, "how many")
	parse(fs, args)
	if *arm != "" {
		if *armID != "" {
			return errors.New("give -arm or -arm-id, not both")
		}
		dir, err := p.arms()
		if err != nil {
			return err
		}
		a, err := config.LoadArm(dir, *arm)
		if err != nil {
			return err
		}
		*armID = a.ID
	}
	for k, v := range map[string]string{"batch": *batch, "verdict": *verdict, "task": *taskID, "suite": *suite, "model": *model, "arm_id": *armID, "arm": *armName, "state": *state} {
		if v != "" {
			q.Set(k, v)
		}
	}
	if *imported {
		q.Set("imported", "true")
	}
	q.Set("limit", fmt.Sprint(*limit))
	c, err := dial()
	if err != nil {
		return err
	}
	var runs []daemon.RunView
	if err := c.do(ctx, "GET", "/v1/runs?"+q.Encode(), nil, &runs); err != nil {
		return err
	}
	if c.json {
		return printJSON(runs)
	}
	w := table()
	fmt.Fprintln(w, "RUN\tSTATE\tVERDICT\tTASK\tARM\tMODEL\tSDK\tWALL\tREASON")
	for _, r := range runs {
		wall := ""
		if r.WallMS > 0 {
			wall = human.Millis(float64(r.WallMS))
		}
		reason := r.VerdictReason
		if len(reason) > 60 {
			reason = reason[:57] + "..."
		}
		state := r.State
		switch {
		case r.Held:
			state = "held"
		case r.Pausing:
			state = "pausing"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.ID, state, r.Verdict, r.Task, r.Arm, r.Model, r.SDKRelease, wall, reason)
	}
	return w.Flush()
}

func runShow(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run show", flag.ExitOnError)
	_, dial := addClient(fs)
	rest := parse(fs, args)
	if len(rest) != 1 {
		return errors.New("usage: automaticum run show <run>")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	var r daemon.RunView
	if err := c.do(ctx, "GET", "/v1/runs/"+url.PathEscape(rest[0]), nil, &r); err != nil {
		return err
	}
	if c.json {
		return printJSON(r)
	}
	line := func(k, v string) {
		if v != "" {
			fmt.Printf("%-16s %s\n", k, v)
		}
	}
	// What the arm stated in place of the plugin's own resolution comes
	// before anything else (D165).
	for _, o := range r.Overrides {
		fmt.Println(o)
	}
	line("run", r.ID)
	line("state", r.State)
	if r.Held || r.Pausing {
		line("hold", holdText(r.Held, r.HeldSince, r.Pausing))
	}
	line("verdict", r.Verdict)
	line("reason", r.VerdictReason)
	line("verdict before", r.PriorVerdict)
	line("agent ended", r.AgentEnd)
	if r.Claimed != nil {
		line("claimed success", fmt.Sprint(*r.Claimed))
	}
	line("task", fmt.Sprintf("%s, version %d", r.Task, r.TaskVersion))
	line("arm", strings.TrimSpace(r.Arm+" "+r.ArmID))
	if b := r.Baseline; b != nil {
		switch {
		case b.Note != "" && b.Arm == "":
			line("baseline", b.Note)
		case b.Note != "":
			line("baseline", fmt.Sprintf("%s (%s): %s", b.Arm, b.Source, b.Note))
		case len(b.Differs) == 0:
			line("baseline", fmt.Sprintf("%s (%s): the same in every field", b.Arm, b.Source))
		default:
			line("baseline", fmt.Sprintf("%s (%s); the arm differs in:", b.Arm, b.Source))
			for _, d := range b.Differs {
				fmt.Printf("  * %s\n", d)
			}
		}
	}
	line("batch", r.Batch)
	line("campaign", r.Campaign)
	line("retries", r.RetryOf)
	line("retried by", r.RetriedBy)
	if r.Host != "" {
		line("lane", r.Lane+" on "+r.Host)
	} else {
		line("lane", r.Lane)
	}
	if r.Cpuset != "" {
		line("cpuset", r.Cpuset+", the lane's (D160)")
	}
	line("endpoint", r.Endpoint)
	line("model", strings.TrimSpace(r.Provider+" "+r.Model))
	line("thinking", r.Thinking)
	if r.Seed != nil {
		line("seed", fmt.Sprintf("%d, from the batch's seed list (D159)", *r.Seed))
	}
	if r.SDKRelease != "" {
		line("SDK release", r.SDKRelease)
	} else if r.State == "finished" && !r.Imported {
		line("SDK release", "not established")
	}
	for _, f := range r.Findings {
		if f.Detector == ingest.PromptTemplateUsed {
			line("prompt template", templateText(f.Evidence))
		}
		if f.Detector == ingest.ThinkingResolved {
			line("thinking budget", thinkingResolvedText(f.Evidence))
			line("prior reasoning", historyText(f.Evidence))
		}
	}
	if !r.StartedAt.IsZero() {
		line("started", human.Time(r.StartedAt))
	}
	if r.WallMS > 0 {
		wall := human.Millis(float64(r.WallMS))
		var held struct {
			MS int64 `json:"held_ms"`
		}
		if json.Unmarshal(r.Provenance, &held); r.Paused || held.MS > 0 {
			wall += fmt.Sprintf(" (paused for %s more, which is not counted)", human.Millis(float64(held.MS)))
		}
		line("wall", wall)
	}
	printInference(r)
	if len(r.Blobs) > 0 {
		fmt.Println("\nraw material:")
		w := table()
		for _, b := range r.Blobs {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\n", b.Kind, b.Name, human.Bytes(b.Size), b.Hash[:12])
		}
		w.Flush()
	}
	if len(r.Metrics) > 0 {
		fmt.Println("\nmetrics:")
		w := table()
		for _, m := range r.Metrics {
			// The scripted user's counts say nothing at zero: a run
			// without a script always has them.
			if (strings.HasPrefix(m.Name, "user.") || strings.HasPrefix(m.Name, "mode_switches.") || strings.HasPrefix(m.Name, "guard_trips") || strings.HasPrefix(m.Name, "guard_stop.") || strings.HasPrefix(m.Name, "struggle.") || strings.HasPrefix(m.Name, "transactions.") || strings.HasPrefix(m.Name, "integrity.") || strings.HasPrefix(m.Name, "prompt_template.")) && m.Value == 0 {
				continue
			}
			fmt.Fprintf(w, "  %s\t%s\n", m.Name, human.Metric(m.Name, m.Value))
		}
		w.Flush()
	}
	if len(r.Findings) > 0 {
		fmt.Println("\nfindings:")
		for _, f := range r.Findings {
			fmt.Printf("  %s\n", findingLine(f))
		}
	}
	if len(r.Provenance) > 0 {
		var buf bytes.Buffer
		json.Indent(&buf, r.Provenance, "", "  ")
		fmt.Printf("\nhow it was made:\n%s\n", buf.String())
	}
	fmt.Printf("\nThe resolved arm: automaticum run show %s --json. The first request as sent: automaticum logs %s --wire.\n", r.ID, r.ID)
	return nil
}

// runTail prints what a run in flight prints, as it arrives. A queued run
// is waited for until it starts.
func runTail(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("run tail", flag.ExitOnError)
	_, dial := addClient(fs)
	raw := fs.Bool("raw", false, "print the event lines as the runner wrote them (also with --json)")
	max := fs.Int("max", 2000, "cut a block or a tool's arguments longer than this many characters; 0 keeps everything")
	rest := parse(fs, args)
	if len(rest) != 1 {
		return errors.New("usage: automaticum run tail <run> [--raw] [--max 2000]")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	var rv daemon.RunView
	if err := c.do(ctx, "GET", "/v1/runs/"+url.PathEscape(rest[0]), nil, &rv); err != nil {
		return err
	}
	if rv.State == "queued" {
		fmt.Fprintf(os.Stderr, "automaticum: run %s is queued; waiting for it to start\n", rv.ID)
		wt := &waiter{c: c, poll: 5 * time.Second}
		if _, err := wt.until(ctx, wait.KindRun, rv.ID, "started", -1); err != nil {
			return err
		}
	}
	resp, err := c.open(ctx, "GET", "/v1/runs/"+url.PathEscape(rest[0])+"/stream", nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	rd := bufio.NewReaderSize(resp.Body, 1<<20)
	render := &ingest.Renderer{Max: *max}
	for {
		line, err := rd.ReadString('\n')
		if data, ok := strings.CutPrefix(strings.TrimRight(line, "\n"), "data: "); ok && data != "{}" {
			if *raw || c.json {
				fmt.Println(data)
			} else {
				for _, out := range render.Line([]byte(data)) {
					fmt.Println(out)
				}
			}
		}
		if err != nil {
			return nil
		}
	}
}

func runPost(verb, done string) func(context.Context, []string) error {
	return func(ctx context.Context, args []string) error {
		fs := flag.NewFlagSet("run "+verb, flag.ExitOnError)
		_, dial := addClient(fs)
		m := addMutation(fs)
		reason := fs.String("reason", "", "why (needed to mark a run invalid)")
		keep := fs.Bool("keep-model", false, "pause: hold the run but leave its model loaded")
		wait := fs.Bool("wait", false, "pause: return once the run is held with no request open (exit 5 if it ends first)")
		timeout := fs.Duration("timeout", 0, "pause --wait: give up after this long (exit 4); 0 waits as long as it takes")
		task := fs.Int64("task", 0, "held: the server's task that was held, from its log")
		decoded := fs.Int("n-decoded", 0, "held: the tokens the server had decoded for it, from its log")
		source := fs.String("source", "", "held: where that was read, e.g. the server's log and its time")
		rest := parse(fs, args)
		if len(rest) != 1 {
			return fmt.Errorf("usage: automaticum run %s <run> [--dry-run] [--idempotency-key K]", verb)
		}
		c, err := dial()
		if err != nil {
			return err
		}
		var in any
		switch verb {
		case "invalidate":
			in = map[string]string{"reason": *reason}
		case "held":
			in = map[string]any{"task": *task, "n_decoded": *decoded, "source": *source}
		case "pause":
			in = map[string]bool{"keep_model": *keep}
		}
		var out map[string]any
		if err := c.do(ctx, "POST", m.on(c, "/v1/runs/"+url.PathEscape(rest[0])+"/"+verb), in, &out); err != nil {
			return err
		}
		if c.json {
			return printJSON(out)
		}
		if verb == "abort" {
			var started *time.Time
			if s, ok := out["started_at"].(string); ok {
				if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
					started = &t
				}
			}
			fmt.Println(abortCost(rest[0], started, m.dryNote()))
			return nil
		}
		if *m.dry {
			detail, _ := out["detail"].(string)
			if detail == "" {
				detail = done
			}
			fmt.Printf("%s%s would be %s\n", m.dryNote(), rest[0], strings.TrimPrefix(detail, "is "))
			return nil
		}
		fmt.Printf("%s: %s\n", rest[0], done)
		if verb == "pause" && *wait {
			return waitHeld(ctx, c, rest, *timeout, true)
		}
		return nil
	}
}

// logs prints one kind of a run's raw material.
func logs(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	_, dial := addClient(fs)
	kinds := map[string]*bool{
		"events":        fs.Bool("events", false, "the event stream (the default)"),
		"wire":          fs.Bool("wire", false, "every request and response as sent"),
		"runner_stderr": fs.Bool("runner", false, "what the runner wrote to stderr"),
		"oracle":        fs.Bool("oracle", false, "the oracle's output"),
	}
	kind := fs.String("kind", "", "any other kind, as `run show` lists them")
	name := fs.String("name", "", "the name, when a run has several of one kind")
	grep := fs.String("grep", "", "only the lines that match this regular expression (on the transcript with --render)")
	turn := fs.Int("turn", 0, "events: only the lines of this turn; wire: only the turn-th request")
	rendered := fs.Bool("render", false, "events: the transcript as `run tail` prints it, not the raw lines")
	max := fs.Int("max", 0, "with --render, cut a block longer than this many characters; 0 keeps everything")
	rest := parse(fs, args)
	if len(rest) != 1 {
		return errors.New("usage: automaticum logs <run> [--events|--wire|--runner|--oracle|--kind K] [--grep RE] [--turn N] [--render]")
	}
	var re *regexp.Regexp
	if *grep != "" {
		var err error
		if re, err = regexp.Compile(*grep); err != nil {
			return fmt.Errorf("--grep: %v", err)
		}
	}
	chosen := *kind
	for k, set := range kinds {
		if *set {
			chosen = k
		}
	}
	if chosen == "" {
		chosen = "events"
	}
	c, err := dial()
	if err != nil {
		return err
	}
	path := "/v1/runs/" + url.PathEscape(rest[0]) + "/blobs/" + url.PathEscape(chosen)
	if *name != "" {
		path += "?name=" + url.QueryEscape(*name)
	}
	resp, err := c.open(ctx, "GET", path, nil)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	notePartial(rest[0], resp)
	if re == nil && *turn == 0 && !*rendered {
		_, err = io.Copy(os.Stdout, resp.Body)
		return err
	}
	if *turn > 0 && chosen != "events" && chosen != "wire" {
		return errors.New("--turn reads the events or the wire")
	}
	if *rendered && chosen != "events" {
		return errors.New("--render reads the events")
	}
	// The turn of an event line is the last iteration_start before it; a
	// wire line is one request, the turn-th of the run.
	render := &ingest.Renderer{Max: *max}
	sc := bufio.NewScanner(resp.Body)
	sc.Buffer(make([]byte, 1<<20), 512<<20)
	n := 0
	for sc.Scan() {
		line := sc.Bytes()
		n++
		out := []string{string(line)}
		if chosen == "events" {
			shown := render.Line(line)
			if *rendered {
				out = shown
			}
			if *turn > 0 && render.Turn() != *turn {
				continue
			}
		} else if *turn > 0 && n != *turn {
			continue
		}
		for _, o := range out {
			if re == nil || re.MatchString(o) {
				fmt.Println(o)
			}
		}
	}
	return sc.Err()
}

// notices prints the SDK's notices of some runs with their sentences: a
// metric counts them by key (notices.<key>, 070 §2) and leaves the
// sentence out, so this is where it is read.
func notices(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("notices", flag.ExitOnError)
	_, dial := addClient(fs)
	var runs, batches list
	fs.Var(&runs, "run", "a run; give it several times")
	fs.Var(&batches, "batch", "every finished run of a batch; give it several times")
	key := fs.String("key", "", "only this key, as compare prints it, with or without notices.; a shorter key takes every phase under it (status.loop_detection)")
	rest := parse(fs, args)
	runs = append(runs, rest...)
	if len(runs) == 0 && len(batches) == 0 {
		return errors.New("usage: automaticum notices [--key K] (<run> ... | --run R ... | --batch B ...)")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	for _, b := range batches {
		var listed []daemon.RunView
		if err := c.do(ctx, "GET", "/v1/runs?limit=10000&batch="+url.QueryEscape(b), nil, &listed); err != nil {
			return err
		}
		if len(listed) == 0 {
			return fmt.Errorf("batch %s has no runs", b)
		}
		// The list is newest first; the notices read best in the order run.
		// A run SKIPPED never started and has no events.
		for i := len(listed) - 1; i >= 0; i-- {
			if listed[i].State == "finished" && listed[i].Verdict != "SKIPPED" {
				runs = append(runs, listed[i].ID)
			}
		}
	}
	type row struct {
		Run string `json:"run"`
		ingest.Notice
	}
	out := []row{}
	var missing []string
	for _, id := range runs {
		resp, err := c.open(ctx, "GET", "/v1/runs/"+url.PathEscape(id)+"/blobs/events", nil)
		if err != nil {
			missing = append(missing, fmt.Sprintf("%s: %v", id, err))
			continue
		}
		ev := &ingest.Events{KeepNotices: true}
		err = ev.Read(resp.Body)
		resp.Body.Close()
		if err != nil {
			return fmt.Errorf("run %s: %w", id, err)
		}
		for _, n := range ev.NoticeLog {
			if noticeMatch(n.Key, *key) {
				out = append(out, row{id, n})
			}
		}
	}
	if c.json {
		return printJSON(out)
	}
	w := table()
	fmt.Fprintln(w, "RUN\tTURN\tTIME\tKEY\tNOTICE")
	for _, r := range out {
		fmt.Fprintf(w, "%s\t%d\t%s\t%s\t%s\n", r.Run, r.Turn, human.Time(r.T), r.Key, r.Message)
	}
	if err := w.Flush(); err != nil {
		return err
	}
	for _, m := range missing {
		fmt.Fprintf(os.Stderr, "no event stream for run %s\n", m)
	}
	return nil
}

// noticeMatch says whether a notice's key is the one asked, or under it.
func noticeMatch(key, want string) bool {
	want = strings.TrimPrefix(want, "notices.")
	return want == "" || key == want || strings.HasPrefix(key, want+".")
}

// findingLine says one finding in one line.
func findingLine(f daemon.FindingView) string {
	head := fmt.Sprintf("%-8s %s", f.Severity, f.Detector)
	switch f.Detector {
	case ingest.WireArm:
	case ingest.ModelIdentity:
		var e struct {
			Tag       string   `json:"tag"`
			NotStated []string `json:"not_stated"`
		}
		json.Unmarshal(f.Evidence, &e)
		return fmt.Sprintf("%s  the model's identity is not on record: %s of %s not stated; add it to the model catalogue (models/ in the configuration)", head, strings.Join(e.NotStated, ", "), e.Tag)
	case ingest.ModelReloaded:
		return fmt.Sprintf("%s  the server loaded the model again %d times after the run's first request, first at request #%d: %s", head, f.Count, f.Turn, f.Evidence)
	case ingest.GPUResidency:
		var e struct {
			Size     int64   `json:"size"`
			SizeVRAM int64   `json:"size_vram"`
			Share    float64 `json:"share"`
		}
		json.Unmarshal(f.Evidence, &e)
		return fmt.Sprintf("%s  the model ended the run only partly on the GPU: %s (%s of %s)", head, human.Percent(e.Share), human.Bytes(e.SizeVRAM), human.Bytes(e.Size))
	case ingest.PromptTemplateUsed:
		return fmt.Sprintf("%s  %s", head, templateText(f.Evidence))
	case ingest.ThinkingResolved:
		text := thinkingResolvedText(f.Evidence)
		if h := historyText(f.Evidence); h != "" {
			text += "; reasoning history " + h
		}
		return fmt.Sprintf("%s  %s", head, text)
	case ingest.PromptTemplateIncomplete:
		var e struct {
			Template       string                     `json:"template"`
			Problems       []ingest.TemplateProblem   `json:"problems"`
			UncoveredTools []string                   `json:"uncovered_tools"`
			FileErrors     []ingest.TemplateFileError `json:"file_errors"`
		}
		json.Unmarshal(f.Evidence, &e)
		var parts []string
		for _, p := range e.Problems {
			parts = append(parts, fmt.Sprintf("%s (%s): %s", p.Code, p.Section, p.Message))
		}
		if len(e.UncoveredTools) > 0 {
			parts = append(parts, "no section, built-in text kept: "+strings.Join(e.UncoveredTools, ", "))
		}
		for _, fe := range e.FileErrors {
			parts = append(parts, fmt.Sprintf("%s (%s) did not parse: %s", fe.FileName, fe.Source, fe.Message))
		}
		return fmt.Sprintf("%s  template %s is missing something: %s", head, e.Template, strings.Join(parts, "; "))
	case detect.RepeatedToolCall:
		var c detect.RepeatedCall
		json.Unmarshal(f.Evidence, &c)
		return fmt.Sprintf("%s  %s called %d times in a row with the same arguments, from turn %d: %s", head, c.Tool, c.Count, c.Turn, c.Input)
	case detect.ShortUnitRepeat, detect.CharRun, detect.SentenceRepeat, detect.Runaway, detect.ReasoningRepetition, detect.ReasoningLoop:
		var fire ingest.Firing
		json.Unmarshal(f.Evidence, &fire)
		how := ""
		if fire.Matching == detect.FirstMatch {
			how = " [older matching: first match only]"
		}
		return fmt.Sprintf("%s  %d of %d %s blocks, first in turn %d: %s%s", head, fire.Blocks, fire.Of, fire.Channel, f.Turn, hitLine(fire.First), how)
	default:
		return fmt.Sprintf("%s  turn %d, %d times  %s", head, f.Turn, f.Count, f.Evidence)
	}
	var d ingest.Deviation
	if json.Unmarshal(f.Evidence, &d) != nil {
		return fmt.Sprintf("%s  %s", head, f.Evidence)
	}
	where := fmt.Sprintf("%d of %d requests, first #%d", d.Requests, d.Of, d.FirstSeq)
	effective := ""
	if d.Effective != "" {
		effective = fmt.Sprintf("; in effect: %s (%s)", d.Effective, d.Source)
	}
	switch d.Kind {
	case ingest.StatedNotSent:
		sent := "nothing"
		if len(d.Sent) > 0 {
			sent = string(d.Sent)
		}
		return fmt.Sprintf("%s  stated, not sent: %s = %s, sent %s as %s%s (%s)", head, d.Arm, d.Stated, d.Field, sent, effective, where)
	case ingest.SentNotStated:
		return fmt.Sprintf("%s  sent, not stated: %s = %s (%s)", head, d.Field, d.Sent, where)
	case ingest.Differs:
		return fmt.Sprintf("%s  differs: %s = %s, sent %s = %s (%s)", head, d.Arm, d.Stated, d.Field, d.Sent, where)
	case ingest.Drift:
		return fmt.Sprintf("%s  changed during the run: %s took %s (%s)", head, d.Field, strings.Join(d.Values, ", "), where)
	}
	return fmt.Sprintf("%s  %s", head, f.Evidence)
}

// templateText is the runner's account of a session's prompt template
// (D155, D157) as one line: the template, over default.md or alone, and
// how it was chosen.
func templateText(raw json.RawMessage) string {
	var t struct {
		Use        string   `json:"use"`
		Name       *string  `json:"name"`
		FileName   string   `json:"file_name"`
		Source     string   `json:"source"`
		Overlaid   bool     `json:"overlaid"`
		Family     *string  `json:"family"`
		Lookup     string   `json:"lookup"`
		SHA256     string   `json:"sha256"`
		Disabled   []string `json:"disabled"`
		DisabledBy string   `json:"disabled_by"`
	}
	if json.Unmarshal(raw, &t) != nil {
		return string(raw)
	}
	what := "none: the SDK's built-in prompt"
	if t.Name != nil {
		what = *t.Name
		if t.Source != "" {
			what += " (" + t.Source + ")"
		}
		if t.Overlaid {
			what += " over default"
		}
	}
	var how string
	switch t.Use {
	case "auto":
		switch {
		case t.Family != nil:
			how = "auto, family " + *t.Family + " from the server"
		case t.Lookup == "asked":
			how = "auto, the server gave no family"
		case t.Lookup == "not_in_build":
			how = "auto, by name and provider: this SDK build does not ask the family"
		default:
			how = "auto, by name and provider"
		}
		if len(t.Disabled) > 0 {
			how += "; left out: " + strings.Join(t.Disabled, ", ") + " (by the " + t.DisabledBy + ")"
		}
	case "custom":
		how = "custom " + t.FileName
		if len(t.SHA256) >= 12 {
			how += ", sha256 " + t.SHA256[:12]
		}
	default:
		how = "forced: use = " + t.Use
	}
	return what + "; " + how
}

// reanalyse derives metrics, tool calls and findings again from what is
// stored.
func reanalyse(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("reanalyse", flag.ExitOnError)
	_, dial := addClient(fs)
	var req daemon.ReanalyseRequest
	fs.StringVar(&req.Run, "run", "", "one run")
	fs.StringVar(&req.Batch, "batch", "", "the runs of one batch")
	fs.BoolVar(&req.Imported, "imported", false, "also the imported runs, which get the detectors' findings only")
	fs.StringVar(&req.Where, "where", "", "only runs whose fields match: key=value,... (suite, task, arm, arm_id, model, verdict, lane, batch, since, until)")
	fs.StringVar(&req.Detector, "detector", "", "say how this detector's firings changed on each run")
	m := addMutation(fs)
	if rest := parse(fs, args); len(rest) != 0 {
		return errors.New("usage: automaticum reanalyse [--run <run> | --batch <batch>] [--where k=v,...] [--detector D] [--imported]")
	}
	c, err := dial()
	if err != nil {
		return err
	}
	var st daemon.ReanalyseStatus
	if err := c.do(ctx, "POST", m.on(c, "/v1/reanalyse"), req, &st); err != nil {
		return err
	}
	if *m.dry {
		if c.json {
			return printJSON(st)
		}
		fmt.Printf("%s%d runs would be analysed again\n", m.dryNote(), st.Total)
		return nil
	}
	// The daemon does the work; this only watches it.
	shown := time.Now()
	for st.Running {
		select {
		case <-ctx.Done():
			fmt.Printf("the reanalysis goes on in the daemon: %d of %d runs done\n", st.Done, st.Total)
			return nil
		case <-time.After(time.Second):
		}
		if err := c.do(ctx, "GET", "/v1/reanalyse", nil, &st); err != nil {
			if ctx.Err() != nil {
				continue
			}
			return err
		}
		if !c.json && st.Running && time.Since(shown) >= 30*time.Second {
			fmt.Printf("%d of %d runs\n", st.Done, st.Total)
			shown = time.Now()
		}
	}
	if c.json {
		return printJSON(st)
	}
	fmt.Printf("%d runs analysed again in %s\n", st.Done-len(st.Failed), human.Duration(st.Ended.Sub(st.Started)))
	if req.Detector != "" {
		fmt.Printf("%s: its firings changed on %d runs\n", req.Detector, len(st.Changed))
		ids := make([]string, 0, len(st.Changed))
		for id := range st.Changed {
			ids = append(ids, id)
		}
		sort.Strings(ids)
		for _, id := range ids {
			fmt.Printf("  %s: %s\n", id, st.Changed[id])
		}
	}
	for id, why := range st.Failed {
		fmt.Printf("  %s: %s\n", id, why)
	}
	if len(st.Failed) > 0 {
		return fmt.Errorf("%d runs could not be analysed", len(st.Failed))
	}
	return nil
}

// hitLine says what a detector counted.
func hitLine(h detect.Hit) string {
	switch h.Detector {
	case detect.Runaway:
		return human.Count(int64(h.Count)) + " characters"
	case detect.CharRun:
		return fmt.Sprintf("%q %d times in a row at character %d", h.Unit, h.Count, h.Offset)
	case detect.ReasoningRepetition:
		return fmt.Sprintf("one paragraph %d times, %.0f%% of the block's paragraphs duplicates: %q", h.Count, h.Share*100, h.Unit)
	case detect.ReasoningLoop:
		switch h.Kind {
		case detect.LowUniqueness:
			return fmt.Sprintf("%d distinct lines in a window of 60: %q", h.Count, h.Unit)
		case detect.LineCycle:
			return fmt.Sprintf("a cycle of %d lines, %d times: %q", h.Period, h.Count, h.Unit)
		}
		return fmt.Sprintf("a phrase of %d characters, %d times in one unbroken line: %q", h.Period, h.Count, h.Unit)
	case detect.SentenceRepeat:
		return fmt.Sprintf("%d times, %.0f%% of the block's sentences: %q", h.Count, h.Share*100, h.Unit)
	}
	return fmt.Sprintf("%q %d times in a row at character %d", h.Unit, h.Count, h.Offset)
}

func orNone(v []string) string {
	if len(v) == 0 {
		return "-"
	}
	return strings.Join(v, ", ")
}

// doctor asks every gate now, without starting a run. It fails when a gate
// refuses.
func doctor(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ExitOnError)
	_, dial := addClient(fs)
	q := url.Values{}
	lane := fs.String("lane", "", "one lane")
	arm := fs.String("arm", "", "one arm; without it, every arm a lane may run")
	tk := fs.String("task", "", "one task")
	all := fs.Bool("all", false, "show every gate's answer, not only those that stand in the way or could not look")
	if rest := parse(fs, args); len(rest) != 0 {
		return errors.New("usage: automaticum doctor [--lane L] [--arm A] [--task T] [--all]")
	}
	for k, v := range map[string]string{"lane": *lane, "arm": *arm, "task": *tk} {
		if v != "" {
			q.Set(k, v)
		}
	}
	c, err := dial()
	if err != nil {
		return err
	}
	var entries []daemon.DoctorEntry
	if err := c.do(ctx, "GET", "/v1/doctor?"+q.Encode(), nil, &entries); err != nil {
		return err
	}
	if c.json {
		return printJSON(entries)
	}
	refused, waits := 0, 0
	for _, e := range entries {
		counts := map[gate.Status]int{}
		for _, g := range e.Gates {
			counts[g.Status]++
		}
		refused += counts[gate.Refuse]
		waits += counts[gate.Wait]
		fmt.Printf("%s  %s  %s: %d pass, %d refuse, %d wait, %d not looked at\n", e.Lane, e.Arm, e.Task,
			counts[gate.Pass], counts[gate.Refuse], counts[gate.Wait], counts[gate.Unchecked])
		w := table()
		for _, g := range e.Gates {
			if *all || g.Status != gate.Pass {
				fmt.Fprintf(w, "  %s\t%s\t%s\n", g.Status, g.Gate, g.Detail)
			}
		}
		w.Flush()
	}
	if len(entries) == 0 {
		fmt.Println("nothing to ask: no lane, arm and task match")
	}
	switch {
	case refused > 0:
		return fmt.Errorf("%d gates refuse", refused)
	case waits > 0:
		fmt.Printf("%d gates say wait: a run would stay queued\n", waits)
	}
	return nil
}

// printInference says where and on what a run's model ran, each fact with
// where it comes from, and the sampling parameters that were in effect.
func printInference(r daemon.RunView) {
	var p struct {
		Inference      *run.Inference `json:"inference"`
		EndpointBefore *run.Identity  `json:"endpoint_before"`
	}
	if json.Unmarshal(r.Provenance, &p) != nil || (p.Inference == nil && p.EndpointBefore == nil) {
		return
	}
	or := func(v, missing string) string {
		if strings.TrimSpace(v) == "" {
			return missing
		}
		return v
	}
	fmt.Println("\nwhere and what:")
	w := table()
	row := func(k, v, source string) { fmt.Fprintf(w, "  %s\t%s\t%s\n", k, v, source) }
	inf := p.Inference
	if inf == nil {
		// A run made before this was recorded: only what the server said.
		e := p.EndpointBefore
		row("inference point", strings.TrimSpace(r.Endpoint+" ("+e.Kind+" "+e.ServerVersion+")"), "server")
		row("endpoint host", "not recorded", "")
		row("GPU", "not recorded", "")
		row("model tag", e.Model, "arm")
		row("model, by the server", string(e.Details), "server")
		row("model, stated", "not recorded", "")
		w.Flush()
	} else {
		point := inf.Endpoint + " (" + inf.Kind + " " + inf.ServerVersion
		if inf.Engine != "" {
			point += ", engine " + inf.Engine
		}
		row("inference point", point+")", "server")
		if l := inf.AddedLater; l != nil {
			row("added to the record", human.Time(l.At), l.Source)
		}
		row("endpoint host", or(inf.Host, "not declared"), "configuration")
		row("lane host", inf.LaneHost, "configuration")
		gpu := or(inf.GPU.Declared, "not declared")
		if inf.GPU.VRAMGB > 0 {
			gpu += fmt.Sprintf(", %s GB", human.Number(inf.GPU.VRAMGB))
		}
		row("GPU", gpu, "declared in the configuration, not measured")
		if inf.GPU.Share != nil {
			row("model on the GPU", human.Percent(*inf.GPU.Share), "server, after the run")
		}
		row("model tag", inf.Model.Tag, "arm")
		var said struct {
			Quantization string `json:"quantization_level"`
			Size         string `json:"parameter_size"`
		}
		if json.Unmarshal(inf.Model.Server, &said) == nil && said.Quantization != "" {
			row("quantization", strings.TrimSpace(said.Quantization+" "+said.Size), "server, at the start of this run")
		}
		if len(inf.Model.Digest) >= 12 {
			row("model digest", inf.Model.Digest[:12], "server")
		}
		if st := inf.Model.Stated; st != nil {
			from := "catalogue"
			if len(st.Queried) > 0 {
				from = "weights file (" + strings.Join(st.Queried, ", ") + "), read through the server"
			}
			row("model family", or(strings.TrimSpace(st.Family+" "+st.Size), "not stated"), from)
			row("model variant", or(st.Variant, "not stated"), "catalogue")
			if st.Lineage != "" {
				row("lineage", st.Lineage, "catalogue")
			}
		} else {
			row("model family", "not stated", "the catalogue has no entry for this tag")
			row("model variant", "not stated", "")
		}
		var srv struct {
			Family string `json:"family"`
			Size   string `json:"parameter_size"`
			Quant  string `json:"quantization_level"`
			Format string `json:"format"`
		}
		if json.Unmarshal(inf.Model.Server, &srv) == nil && srv.Family != "" {
			row("model, by the server", strings.TrimSpace(srv.Family+" "+srv.Size+" "+srv.Quant+" "+srv.Format), "server")
		}
		wt := inf.Model.Weights
		if base := fmt.Sprint(wt["general.base_model.0.name"]); wt["general.base_model.0.name"] != nil {
			text := base
			if by, ok := wt["general.quantized_by"].(string); ok && by != "" {
				text += ", quantized by " + by
			}
			if n, ok := wt["general.parameter_count"].(float64); ok {
				text += ", " + human.Count(int64(n)) + " parameters"
			}
			row("model, by the weights file", text, "weights file")
		}
		w.Flush()
	}
	if len(r.Settings) > 0 {
		fmt.Println("\nsampling and thinking, as in effect:")
		w := table()
		fmt.Fprintln(w, "  PARAMETER\tIN EFFECT\tWHY\tARM STATES\tSENT\tTAG'S OWN\tNOTE")
		dash := func(v string) string { return or(v, "-") }
		for _, s := range r.Settings {
			fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\n", s.Name, s.Effective, s.Source, dash(s.Stated), dash(s.Sent), dash(s.Tag), s.Note)
		}
		w.Flush()
	}
}

// addLimits adds --wall-s and --idle-s, a batch's own limits (D107), and
// returns what was given: nil when neither was.
func addLimits(fs *flag.FlagSet) func() *run.Override {
	wall := fs.Int("wall-s", -1, "the batch's wall limit in seconds, in place of the arm's and the task's (it may lengthen a run)")
	idle := fs.Int("idle-s", -1, "the batch's idle limit in seconds, 0 for none, in place of the arm's and the task's")
	return func() *run.Override {
		var o run.Override
		if *wall >= 0 {
			o.WallS = wall
		}
		if *idle >= 0 {
			o.IdleS = idle
		}
		if o.Empty() {
			return nil
		}
		return &o
	}
}

// notePartial says on stderr that a blob came from a run in flight: what
// it has so far, not the whole run's.
func notePartial(run string, resp *http.Response) {
	if p := resp.Header.Get(daemon.PartialHeader); p != "" {
		fmt.Fprintf(os.Stderr, "run %s is %s\n", run, p)
	}
}
