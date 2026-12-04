package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"text/tabwriter"

	"github.com/mann1x/automaticum/internal/config"
	"github.com/mann1x/automaticum/internal/docker"
	"github.com/mann1x/automaticum/internal/human"
	"github.com/mann1x/automaticum/internal/task"
)

// errFailed ends a command whose output already said what is wrong.
var errFailed = errors.New("failed")

// place is where a command finds the checkout and the configuration.
type place struct {
	repo, cfg *string
	json      *bool
}

func addPlace(fs *flag.FlagSet) place {
	return place{
		repo: fs.String("repo", os.Getenv("AUTOMATICUM_REPO"), "checkout with tasks/ and images/"),
		cfg:  fs.String("config", os.Getenv("AUTOMATICUM_CONFIG"), "configuration directory"),
		json: fs.Bool("json", false, "print JSON"),
	}
}

// local loads the configuration directory; it is an error to have none.
func (p place) local() (*config.Local, error) {
	if *p.cfg == "" {
		return nil, errors.New("no configuration directory: give --config or set AUTOMATICUM_CONFIG")
	}
	return config.LoadLocal(*p.cfg)
}

// client loads what a client of the daemon needs: its address and token,
// whatever the state of the lanes and endpoints (config.LoadClient).
func (p place) client() (*config.Local, error) {
	if *p.cfg == "" {
		return nil, errors.New("no configuration directory: give --config or set AUTOMATICUM_CONFIG")
	}
	return config.LoadClient(*p.cfg)
}

// root is the checkout: the flag, else the configuration's, else here.
func (p place) root() string {
	if *p.repo != "" {
		return *p.repo
	}
	if *p.cfg != "" {
		if l, err := config.LoadLocal(*p.cfg); err == nil && l.Daemon.Repo != "" {
			return l.Daemon.Repo
		}
	}
	return "."
}

// arms is the installation's arms directory, in its configuration (D118).
func (p place) arms() (string, error) {
	l, err := p.local()
	if err != nil {
		return "", err
	}
	return l.ArmsDir(), nil
}

// tasks are the repository's tasks/ and the private root of the local
// configuration, when it names one (D105).
func (p place) tasks() task.Roots {
	r := task.Roots{Public: filepath.Join(p.root(), "tasks")}
	if *p.cfg != "" {
		if l, err := config.LoadLocal(*p.cfg); err == nil {
			r.Private = l.Daemon.PrivateTasks
		}
	}
	return r
}

// parse parses flags wherever they stand among the arguments and returns the
// arguments that are not flags.
func parse(fs *flag.FlagSet, args []string) []string {
	var rest []string
	for {
		fs.Parse(args)
		args = fs.Args()
		if len(args) == 0 {
			return rest
		}
		rest = append(rest, args[0])
		args = args[1:]
	}
}

func table() *tabwriter.Writer { return tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0) }

func armValidate(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("arm validate", flag.ExitOnError)
	p := addPlace(fs)
	args = parse(fs, args)
	local, err := p.local()
	if err != nil {
		return err
	}
	names := args
	if len(names) == 0 {
		paths, err := filepath.Glob(filepath.Join(local.ArmsDir(), "*.toml"))
		if err != nil {
			return err
		}
		for _, f := range paths {
			names = append(names, strings.TrimSuffix(filepath.Base(f), ".toml"))
		}
		if len(names) == 0 {
			return fmt.Errorf("no arms in %s", local.ArmsDir())
		}
	}
	type result struct {
		Arm      string `json:"arm"`
		Valid    bool   `json:"valid"`
		Template bool   `json:"template,omitempty"`
		ID       string `json:"id,omitempty"`
		Problem  string `json:"problem,omitempty"`
	}
	var results []result
	bad := 0
	for _, name := range names {
		a, err := config.LoadArm(local.ArmsDir(), name)
		if err == nil && !a.Template && local.Endpoints[a.Endpoint] == nil {
			err = fmt.Errorf("arm %s names endpoint %q, which this installation does not have", name, a.Endpoint)
		}
		switch {
		case err != nil:
			bad++
			results = append(results, result{Arm: name, Problem: err.Error()})
		case a.Template:
			results = append(results, result{Arm: name, Valid: true, Template: true})
		default:
			results = append(results, result{Arm: name, Valid: true, ID: a.ID})
		}
	}
	if *p.json {
		if err := printJSON(results); err != nil {
			return err
		}
	} else {
		for _, r := range results {
			switch {
			case r.Problem != "":
				fmt.Println(r.Problem)
			case r.Template:
				fmt.Printf("%s: template, checked through the arms that extend it\n", r.Arm)
			default:
				fmt.Printf("%s: valid, %s\n", r.Arm, r.ID[:12])
			}
		}
	}
	if bad > 0 {
		return errFailed
	}
	return nil
}

func armShow(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("arm show", flag.ExitOnError)
	p := addPlace(fs)
	args = parse(fs, args)
	if len(args) != 1 {
		return errors.New("usage: automaticum arm show <arm>")
	}
	dir, err := p.arms()
	if err != nil {
		return err
	}
	a, err := config.LoadArm(dir, args[0])
	if err != nil {
		return err
	}
	if *p.json {
		fmt.Printf("%s\n", a.Resolved())
		return nil
	}
	if a.Template {
		fmt.Printf("arm  %s\nid   none: a template is never run\n\n", a.Name)
	} else {
		fmt.Printf("arm  %s\nid   %s\n\n", a.Name, a.ID)
	}
	values := config.Values(a)
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	w := table()
	for _, k := range keys {
		fmt.Fprintf(w, "%s\t%s\t%s\n", k, values[k], a.Origins[k])
	}
	return w.Flush()
}

func armDiff(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("arm diff", flag.ExitOnError)
	p := addPlace(fs)
	args = parse(fs, args)
	if len(args) != 2 {
		return errors.New("usage: automaticum arm diff <arm> <arm>")
	}
	dir, err := p.arms()
	if err != nil {
		return err
	}
	a, err := config.LoadArm(dir, args[0])
	if err != nil {
		return err
	}
	b, err := config.LoadArm(dir, args[1])
	if err != nil {
		return err
	}
	lines := config.Diff(a, b)
	if *p.json {
		return printJSON(map[string]any{"a": a.Name, "b": b.Name, "a_id": a.ID, "b_id": b.ID, "same": len(lines) == 0, "differences": lines})
	}
	if len(lines) == 0 && !a.Template && !b.Template {
		fmt.Printf("%s and %s resolve to the same arm, %s\n", a.Name, b.Name, a.ID[:12])
		return nil
	}
	for _, l := range lines {
		fmt.Println(l)
	}
	return nil
}

func taskLs(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("task ls", flag.ExitOnError)
	p := addPlace(fs)
	args = parse(fs, args)
	all, err := task.LoadAll(p.tasks())
	if err != nil {
		return err
	}
	if *p.json {
		type row struct {
			Task     string   `json:"task"`
			Version  int      `json:"version"`
			Layers   []string `json:"layers"`
			Oracles  int      `json:"oracles"`
			Fixtures int      `json:"fixtures"`
			Hash     string   `json:"hash"`
			Training bool     `json:"training,omitempty"`
			Private  bool     `json:"private,omitempty"`
		}
		rows := []row{}
		for _, t := range all {
			rows = append(rows, row{t.Name(), t.Version, t.Layers, len(t.Oracles), len(t.Fixtures), t.Hash, t.Training, t.Private})
		}
		return printJSON(rows)
	}
	w := table()
	fmt.Fprintln(w, "TASK\tVERSION\tLAYERS\tORACLES\tFIXTURES\tHASH")
	for _, t := range all {
		fmt.Fprintf(w, "%s\t%d\t%s\t%d\t%d\t%s\n", t.Name(), t.Version, strings.Join(t.Layers, ","), len(t.Oracles), len(t.Fixtures), t.Hash[:12])
	}
	return w.Flush()
}

func taskShow(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("task show", flag.ExitOnError)
	p := addPlace(fs)
	args = parse(fs, args)
	if len(args) != 1 {
		return errors.New("usage: automaticum task show <task>")
	}
	t, err := task.Find(p.tasks(), args[0])
	if err != nil {
		return err
	}
	if *p.json {
		return printJSON(t)
	}
	fmt.Printf("task     %s\nversion  %d\nhash     %s\nlayers   %s\n", t.Name(), t.Version, t.Hash, strings.Join(t.Layers, ", "))
	fmt.Printf("limits   wall %s, idle %s, oracle %s\n", human.Seconds(float64(t.Limits.WallS)), human.Seconds(float64(t.Limits.IdleS)), human.Seconds(float64(t.Limits.OracleS)))
	for _, a := range t.Artefacts {
		fmt.Printf("artefact %s -> %s, sha256 %s\n", a.Name, a.Output, a.SHA256)
	}
	for _, o := range t.Oracles {
		kind := "pattern"
		if o.ExpectExit != nil {
			kind = "exit code"
		}
		primary := ""
		if o.Primary {
			primary = ", primary"
		}
		fmt.Printf("oracle   %s: %s, judged by %s%s\n", o.Name, strings.Join(o.Command, " "), kind, primary)
	}
	for _, f := range t.Fixtures {
		fmt.Printf("fixture  %s: expect %s\n", f.Name, f.Expect)
	}
	fmt.Printf("\nprompt:\n%s\n\nfiles:\n", strings.TrimRight(t.Prompt, "\n"))
	names := make([]string, 0, len(t.Files))
	for n := range t.Files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		fmt.Printf("  %s  %s\n", t.Files[n][:12], n)
	}
	return nil
}

// taskEnv is where artefacts are built and oracles run on this installation.
func taskEnv(p place) (*task.Env, error) {
	l, err := p.local()
	if err != nil {
		return nil, err
	}
	env := &task.Env{
		Exec:      docker.New(l.Daemon.DockerSocket),
		Artefacts: filepath.Join(l.Daemon.DataRoot, "artefacts"),
		Scratch:   filepath.Join(l.Daemon.DataRoot, "scratch"),
	}
	for _, dir := range []string{env.Artefacts, env.Scratch} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
	}
	return env, nil
}

func taskBuild(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("task build", flag.ExitOnError)
	p := addPlace(fs)
	dry := fs.Bool("dry-run", false, "say which artefacts would be built, where, and whether each is there; build nothing")
	args = parse(fs, args)
	if len(args) != 1 {
		return errors.New("usage: automaticum task build <task>")
	}
	t, err := task.Find(p.tasks(), args[0])
	if err != nil {
		return err
	}
	env, err := taskEnv(p)
	if err != nil {
		return err
	}
	if *dry {
		for i := range t.Artefacts {
			a := &t.Artefacts[i]
			what := "missing: would be built"
			if sum, err := task.HashFile(env.ArtefactPath(a)); err == nil && sum == a.SHA256 {
				what = "present and as pinned: nothing to do"
			} else if err == nil {
				what = "present but not as pinned: would be built again"
			}
			fmt.Printf("%s: %s, pinned sha256 %s, %s\n", a.Name, env.ArtefactPath(a), a.SHA256, what)
		}
		if len(t.Artefacts) == 0 {
			fmt.Printf("%s has no artefacts to build\n", t.Name())
		}
		return nil
	}
	if err := env.BuildAll(ctx, t, os.Stderr); err != nil {
		return err
	}
	if *p.json {
		type built struct {
			Name   string `json:"name"`
			Path   string `json:"path"`
			SHA256 string `json:"sha256"`
		}
		out := []built{}
		for i := range t.Artefacts {
			a := &t.Artefacts[i]
			out = append(out, built{a.Name, env.ArtefactPath(a), a.SHA256})
		}
		return printJSON(map[string]any{"task": t.Name(), "artefacts": out})
	}
	if len(t.Artefacts) == 0 {
		fmt.Printf("%s has no artefacts to build\n", t.Name())
		return nil
	}
	for i := range t.Artefacts {
		a := &t.Artefacts[i]
		fmt.Printf("%s: %s, sha256 %s\n", a.Name, env.ArtefactPath(a), a.SHA256)
	}
	return nil
}

func oracleVerify(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("oracle verify", flag.ExitOnError)
	p := addPlace(fs)
	repeats := fs.Int("repeats", 3, "how many times each fixture is judged")
	args = parse(fs, args)
	if len(args) != 1 {
		return errors.New("usage: automaticum oracle verify <task>")
	}
	t, err := task.Find(p.tasks(), args[0])
	if err != nil {
		return err
	}
	env, err := taskEnv(p)
	if err != nil {
		return err
	}
	if err := env.BuildAll(ctx, t, os.Stderr); err != nil {
		return err
	}
	results, err := env.Verify(ctx, t, *repeats)
	if err != nil {
		return err
	}
	bad := 0
	for _, r := range results {
		if !r.OK {
			bad++
		}
	}
	if *p.json {
		proven := bad == 0
		if proven {
			if err := env.RecordProof(t, len(results), *repeats); err != nil {
				return fmt.Errorf("the oracle is proven, but the record of it could not be written: %w", err)
			}
		}
		if err := printJSON(map[string]any{"task": t.Name(), "proven": proven, "repeats": *repeats, "fixtures": results}); err != nil {
			return err
		}
		if !proven {
			return errFailed
		}
		return nil
	}
	bad = 0
	w := table()
	fmt.Fprintln(w, "FIXTURE\tEXPECT\tRUNS\tRESULT")
	for _, r := range results {
		var got []string
		for _, run := range r.Runs {
			switch {
			case run.Err != "":
				got = append(got, "error")
			case run.Passed:
				got = append(got, "pass")
			default:
				got = append(got, "fail")
			}
		}
		verdict := "ok"
		if !r.OK {
			verdict = "WRONG"
			bad++
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\n", r.Fixture, r.Expect, strings.Join(got, " "), verdict)
	}
	w.Flush()
	if bad > 0 {
		fmt.Printf("%s: the oracle is not proven: %d of %d fixtures judged wrongly or unevenly\n", t.Name(), bad, len(results))
		return errFailed
	}
	if err := env.RecordProof(t, len(results), *repeats); err != nil {
		return fmt.Errorf("the oracle is proven, but the record of it could not be written: %w", err)
	}
	fmt.Printf("%s: the oracle is proven on %d fixtures, %d runs each\n", t.Name(), len(results), *repeats)
	return nil
}

func laneLs(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("lane ls", flag.ExitOnError)
	p := addPlace(fs)
	args = parse(fs, args)
	l, err := p.local()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(l.Lanes))
	for n := range l.Lanes {
		names = append(names, n)
	}
	sort.Strings(names)
	if *p.json {
		out := []*config.Lane{}
		for _, n := range names {
			out = append(out, l.Lanes[n])
		}
		return printJSON(out)
	}
	w := table()
	fmt.Fprintln(w, "LANE\tHOST\tENDPOINTS\tUSER\tCPUS\tMEMORY GB\tPIDS\tCPUSET")
	for _, n := range names {
		ln := l.Lanes[n]
		cpuset := ln.Cpuset
		if cpuset == "" {
			cpuset = "-"
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%g\t%g\t%d\t%s\n", n, ln.Host, strings.Join(ln.Endpoints, ","), ln.User, ln.CPUs, ln.MemoryGB, ln.Pids, cpuset)
	}
	return w.Flush()
}

// endpointLs prints names, kinds and hosts. It never prints an address: the
// output of a command ends up in reports and issues.
func endpointLs(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("endpoint ls", flag.ExitOnError)
	p := addPlace(fs)
	address := fs.Bool("address", false, "also print each endpoint's address")
	args = parse(fs, args)
	l, err := p.local()
	if err != nil {
		return err
	}
	names := make([]string, 0, len(l.Endpoints))
	for n := range l.Endpoints {
		names = append(names, n)
	}
	sort.Strings(names)
	if *p.json {
		type row struct {
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			Host     string `json:"host"`
			Capacity int    `json:"capacity"`
			Key      bool   `json:"api_key"`
			Address  string `json:"address,omitempty"`
		}
		out := []row{}
		for _, n := range names {
			e := l.Endpoints[n]
			r := row{n, e.Kind, e.Host, e.Capacity, e.APIKeyFile != "", ""}
			if *address {
				r.Address = e.BaseURL
			}
			out = append(out, r)
		}
		return printJSON(out)
	}
	w := table()
	head := "ENDPOINT\tKIND\tHOST\tCAPACITY\tKEY"
	if *address {
		head += "\tADDRESS"
	}
	fmt.Fprintln(w, head)
	for _, n := range names {
		e := l.Endpoints[n]
		key := "no"
		if e.APIKeyFile != "" {
			key = "yes"
		}
		line := fmt.Sprintf("%s\t%s\t%s\t%d\t%s", n, e.Kind, e.Host, e.Capacity, key)
		if *address {
			line += "\t" + e.BaseURL
		}
		fmt.Fprintln(w, line)
	}
	return w.Flush()
}
