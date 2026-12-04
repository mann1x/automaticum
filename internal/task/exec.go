package task

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"

	"github.com/mann1x/automaticum/internal/docker"
)

// Executor runs a container to its end. *docker.Client is one.
type Executor interface {
	Run(ctx context.Context, s docker.Spec, timeout time.Duration, stdout, stderr io.Writer, onStart func(id string)) (docker.Result, error)
}

// Env is where task work happens on this installation.
type Env struct {
	Exec Executor
	// Artefacts is the directory built artefacts are kept in, by hash.
	Artefacts string
	// Scratch is a directory for short-lived copies of workspaces. It must
	// be on a real disk, not a RAM-backed one.
	Scratch string
	// User is the "uid:gid" containers run as, and the owner of the
	// workspaces. Empty means "1000:1000".
	User string
	// BuildTimeout bounds an artefact build; zero means ten minutes.
	BuildTimeout time.Duration
}

func (e *Env) user() string {
	if e.User == "" {
		return "1000:1000"
	}
	return e.User
}

// As returns the user a container runs as and the capabilities it has,
// for a run_as of a task or an oracle: the lane's user and none, or root
// and the engine's defaults (D110).
func As(runAs, laneUser string) (string, []string) {
	if runAs == Root {
		return "0:0", docker.DefaultCapabilities
	}
	return laneUser, nil
}

type cpusetKey struct{}

// WithCpuset gives the oracles run with ctx the lane's cpuset (D160): an
// oracle at the end of a run or for a rescore runs on the run's lane, and
// keeps to the CPUs the lane is pinned to. Empty: any CPU.
func WithCpuset(ctx context.Context, cpuset string) context.Context {
	if cpuset == "" {
		return ctx
	}
	return context.WithValue(ctx, cpusetKey{}, cpuset)
}

// CpusetOf is the cpuset WithCpuset gave ctx, or "".
func CpusetOf(ctx context.Context) string {
	s, _ := ctx.Value(cpusetKey{}).(string)
	return s
}

// Resources are the limits a task's container gets, given the lane's
// (zero: none): the task's own where it sets them, never more than the
// lane's (D112).
func Resources(l Limits, laneCPUs float64, laneMemoryBytes int64) (nanoCPUs, memoryBytes int64) {
	cpus, mem := laneCPUs, laneMemoryBytes
	if l.CPUs > 0 && (cpus == 0 || l.CPUs < cpus) {
		cpus = l.CPUs
	}
	if m := int64(l.MemoryMB) << 20; m > 0 && (mem == 0 || m < mem) {
		mem = m
	}
	return int64(cpus * 1e9), mem
}

// ErrArtefactChanged means a build gave another result than the task pins.
var ErrArtefactChanged = errors.New("task: built artefact does not match its pinned sha256")

// ArtefactPath is where an artefact with this hash is kept.
func (e *Env) ArtefactPath(a *Artefact) string {
	return filepath.Join(e.Artefacts, a.SHA256, a.Output)
}

// Build makes sure the artefact exists under Env.Artefacts with the pinned
// hash, building it if it is not there, and returns its path. A build whose
// result has another hash is refused and nothing is kept.
func (e *Env) Build(ctx context.Context, t *Task, a *Artefact, log io.Writer) (string, error) {
	dst := e.ArtefactPath(a)
	if sum, err := HashFile(dst); err == nil {
		if sum == a.SHA256 {
			return dst, nil
		}
		// A damaged copy: rebuild it.
		os.RemoveAll(filepath.Dir(dst))
	}
	out, sum, err := e.build(ctx, t, a, log)
	if out != "" {
		defer os.RemoveAll(out)
	}
	if err != nil {
		return "", err
	}
	if sum != a.SHA256 {
		return "", fmt.Errorf("%w: %s is %s, pinned %s", ErrArtefactChanged, a.Name, sum, a.SHA256)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return "", err
	}
	if err := copyFile(filepath.Join(out, a.Output), dst, 0o555); err != nil {
		return "", err
	}
	return dst, nil
}

// Pin builds an artefact whatever the task pins and returns the sha256 of
// what the build gave, to pin: for an importer that writes the task (066).
// Nothing is kept.
func (e *Env) Pin(ctx context.Context, t *Task, a *Artefact, log io.Writer) (string, error) {
	out, sum, err := e.build(ctx, t, a, log)
	if out != "" {
		os.RemoveAll(out)
	}
	return sum, err
}

// build runs an artefact's build in a fresh directory and returns that
// directory, which the caller removes, and the hash of the output.
func (e *Env) build(ctx context.Context, t *Task, a *Artefact, log io.Writer) (string, string, error) {
	if err := os.MkdirAll(e.Artefacts, 0o755); err != nil {
		return "", "", err
	}
	out, err := os.MkdirTemp(e.Artefacts, ".build-")
	if err != nil {
		return "", "", err
	}
	// The build runs as the lane user and must be able to write its output.
	if err := os.Chmod(out, 0o777); err != nil {
		return out, "", err
	}
	timeout := e.BuildTimeout
	if timeout == 0 {
		timeout = 10 * time.Minute
	}
	res, err := e.Exec.Run(ctx, docker.Spec{
		Image: a.Image, Cmd: a.Command, User: e.user(), Network: "none", WorkDir: "/out",
		Mounts: []docker.Mount{{Source: t.Dir, Target: "/task", ReadOnly: true}, {Source: out, Target: "/out"}},
		Tmpfs:  map[string]string{"/tmp": "exec"},
		Labels: map[string]string{"automaticum": "artefact-build"},
	}, timeout, log, log, nil)
	if err != nil {
		return out, "", fmt.Errorf("task: build %s: %w", a.Name, err)
	}
	if res.TimedOut || res.ExitCode != 0 {
		return out, "", fmt.Errorf("task: build %s: exit %d (timed out: %v)", a.Name, res.ExitCode, res.TimedOut)
	}
	sum, err := HashFile(filepath.Join(out, a.Output))
	if err != nil {
		return out, "", fmt.Errorf("task: build %s produced no %s: %w", a.Name, a.Output, err)
	}
	return out, sum, nil
}

// BuildAll builds every artefact of the task.
func (e *Env) BuildAll(ctx context.Context, t *Task, log io.Writer) error {
	for i := range t.Artefacts {
		if _, err := e.Build(ctx, t, &t.Artefacts[i], log); err != nil {
			return err
		}
	}
	return nil
}

// Manifest is the content of a workspace: path to sha256. Links are recorded
// as "link:<target>".
type Manifest map[string]string

// Hash is the hash of the whole manifest.
func (m Manifest) Hash() string { return hashMap(m) }

// PrepareWorkspace fills the empty directory dir with the task's seed and
// installed artefacts and returns what it placed. The directory must exist
// and be empty: a run never inherits what an earlier one left.
func (e *Env) PrepareWorkspace(t *Task, dir string) (Manifest, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	if len(entries) > 0 {
		return nil, fmt.Errorf("task: workspace %s is not empty", dir)
	}
	if t.Workspace.Seed != "" {
		if err := copyTree(filepath.Join(t.Dir, t.Workspace.Seed), dir); err != nil {
			return nil, err
		}
	}
	if err := e.install(t, dir, nil); err != nil {
		return nil, err
	}
	return ReadManifest(dir)
}

// install copies artefacts into dir. With only set, just that artefact's
// installs are placed.
func (e *Env) install(t *Task, dir string, only *Artefact) error {
	for _, in := range t.Workspace.Install {
		a := t.Artefact(in.Artefact)
		if only != nil && a != only {
			continue
		}
		src := e.ArtefactPath(a)
		if sum, err := HashFile(src); err != nil || sum != a.SHA256 {
			return fmt.Errorf("task: artefact %s is not built or is damaged; build the task first", a.Name)
		}
		mode, _ := in.FileMode()
		dst := filepath.Join(dir, in.Path)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		// Whatever is there now, a link included, is replaced, not followed.
		if err := os.RemoveAll(dst); err != nil {
			return err
		}
		if err := copyFile(src, dst, mode); err != nil {
			return err
		}
	}
	return nil
}

// ReadManifest hashes every file under dir.
func ReadManifest(dir string) (Manifest, error) {
	m := Manifest{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(dir, p)
		r = filepath.ToSlash(r)
		switch {
		case d.IsDir():
		case d.Type()&fs.ModeSymlink != 0:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			m[r] = "link:" + target
		case d.Type().IsRegular():
			sum, err := HashFile(p)
			if err != nil {
				return err
			}
			m[r] = sum
		default:
			m[r] = "special"
		}
		return nil
	})
	return m, err
}

// OracleResult is what one run of an oracle gave.
type OracleResult struct {
	Oracle   string
	Command  []string
	Output   string // stdout and stderr together, as produced
	ExitCode int
	TimedOut bool
	Duration time.Duration
	// Passed is the oracle's answer. It is false when the oracle could not
	// answer; Err says why in that case.
	Passed bool
	// Tampered lists installed artefacts whose copy in the workspace no
	// longer had the pinned hash. The oracle ran from the harness's own
	// copy regardless.
	Tampered []string
	ImageID  string
	Err      string
}

// maxOracleOutput bounds what an oracle may print.
const maxOracleOutput = 4 << 20

// RunOracle runs an oracle on the files of workspace. It works on a copy:
// the workspace is not touched, and the oracle's artefact is installed from
// the harness's own copy over whatever the agent left. The container has no
// network and a read-only root. collected maps each of the task's collect
// paths to a directory with what the agent's container had there; a copy
// of each is at its path in the oracle's container.
func (e *Env) RunOracle(ctx context.Context, t *Task, o *Oracle, workspace string, collected map[string]string) (OracleResult, error) {
	res := OracleResult{Oracle: o.Name, Command: o.Command}
	if err := os.MkdirAll(e.Scratch, 0o755); err != nil {
		return res, err
	}
	tmp, err := os.MkdirTemp(e.Scratch, "oracle-")
	if err != nil {
		return res, err
	}
	defer os.RemoveAll(tmp)
	if err := os.Chmod(tmp, 0o755); err != nil {
		return res, err
	}
	if err := copyTree(workspace, tmp); err != nil {
		return res, err
	}
	// What did the agent do to its copies of the installed artefacts?
	for _, in := range t.Workspace.Install {
		if in.Seed {
			continue
		}
		a := t.Artefact(in.Artefact)
		if sum, err := HashFile(filepath.Join(tmp, in.Path)); err != nil || sum != a.SHA256 {
			res.Tampered = append(res.Tampered, in.Path)
		}
	}
	mounts := []docker.Mount{{Source: tmp, Target: "/w", ReadOnly: true}}
	for i, c := range t.Workspace.Collect {
		src, ok := collected[c]
		if !ok {
			return res, fmt.Errorf("task: the oracle of %s needs %s of the agent's container, and it was not collected", t.Name(), c)
		}
		dir := filepath.Join(filepath.Dir(tmp), filepath.Base(tmp)+fmt.Sprintf(".collect-%d", i))
		if err := os.Mkdir(dir, 0o755); err != nil {
			return res, err
		}
		defer os.RemoveAll(dir)
		if err := copyTree(src, dir); err != nil {
			return res, err
		}
		mounts = append(mounts, docker.Mount{Source: dir, Target: c})
	}
	if o.Artefact != "" {
		a := t.Artefact(o.Artefact)
		if t.Installed(o.Artefact) {
			if err := e.install(t, tmp, a); err != nil {
				return res, err
			}
		} else {
			src := e.ArtefactPath(a)
			if sum, err := HashFile(src); err != nil || sum != a.SHA256 {
				return res, fmt.Errorf("task: artefact %s is not built or is damaged; build the task first", a.Name)
			}
			mounts = append(mounts, docker.Mount{Source: src, Target: OracleArtefactDir + "/" + a.Output, ReadOnly: true})
		}
	}
	// /tmp is the oracle's only writable place, and a checker of a
	// compiled language builds its tests there and runs them, so it may
	// hold programs: exec, as in the build container. The paths the
	// oracle names as writable are the same, and open to the oracle's
	// user: a tmpfs over a directory of the image takes that directory's
	// owner and mode otherwise.
	tmpfs := map[string]string{"/tmp": "exec"}
	for _, p := range o.Writable {
		tmpfs[p] = "exec,mode=1777"
	}
	timeout := time.Duration(o.TimeoutS) * time.Second
	if timeout == 0 {
		timeout = time.Duration(t.Limits.OracleS) * time.Second
	}
	if timeout == 0 {
		timeout = 2 * time.Minute
	}
	var out limitedBuffer
	out.max = maxOracleOutput
	start := time.Now()
	user, caps := As(o.RunAs, e.user())
	cpus, mem := Resources(t.Limits, 0, 0)
	r, err := e.Exec.Run(ctx, docker.Spec{
		Image: o.Image, Cmd: o.Command, User: user, CapAdd: caps, Network: "none", WorkDir: "/w", ReadOnlyRoot: true,
		Mounts:   mounts,
		Tmpfs:    tmpfs,
		NanoCPUs: cpus, MemoryBytes: mem, CpusetCpus: CpusetOf(ctx),
		Labels: map[string]string{"automaticum": "oracle"},
	}, timeout, &out, &out, nil)
	res.Duration = time.Since(start)
	res.Output, res.ExitCode, res.TimedOut, res.ImageID = out.String(), r.ExitCode, r.TimedOut, r.ImageID
	if err != nil {
		return res, fmt.Errorf("task: oracle %s: %w", o.Name, err)
	}
	switch {
	case r.TimedOut:
		res.Err = "the oracle timed out"
	case out.truncated:
		res.Err = "the oracle printed more than the output limit"
	case o.pattern != nil:
		res.Passed = o.pattern.MatchString(res.Output)
	default:
		res.Passed = r.ExitCode == *o.ExpectExit
	}
	return res, nil
}

// FixtureResult is how the primary oracle judged one fixture.
type FixtureResult struct {
	Fixture string
	Expect  string
	Runs    []OracleResult
	// OK is true when every run gave the expected answer.
	OK bool
}

// Verify proves the primary oracle against the task's fixtures: each fixture
// is judged repeats times and must get its expected answer every time. It
// returns an error only when the check could not be made; a wrong or flaky
// oracle shows as a FixtureResult that is not OK.
func (e *Env) Verify(ctx context.Context, t *Task, repeats int) ([]FixtureResult, error) {
	if !t.HasFixtures() {
		return nil, fmt.Errorf("task: %s needs a fixture that passes and one that fails", t.Name())
	}
	if repeats < 1 {
		repeats = 1
	}
	o := t.PrimaryOracle()
	var out []FixtureResult
	for _, f := range t.Fixtures {
		ws, err := os.MkdirTemp(e.Scratch, "fixture-")
		if err != nil {
			return nil, err
		}
		fr := FixtureResult{Fixture: f.Name, Expect: f.Expect, OK: true}
		err = func() error {
			defer os.RemoveAll(ws)
			for i := range t.Workspace.Collect {
				defer os.RemoveAll(fmt.Sprintf("%s.collect-%d", ws, i))
			}
			if _, err := e.PrepareWorkspace(t, ws); err != nil {
				return err
			}
			collected, err := e.imageCollect(ctx, t, o, ws)
			if err != nil {
				return err
			}
			for dst, src := range f.Files {
				p := filepath.Join(ws, dst)
				if c := t.Collected(dst); c != "" {
					p = filepath.Join(collected[c], filepath.FromSlash(dst[len(c):]))
				}
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					return err
				}
				os.Remove(p)
				if err := copyFile(filepath.Join(t.Dir, src), p, 0o644); err != nil {
					return err
				}
			}
			for i := 0; i < repeats; i++ {
				r, err := e.RunOracle(ctx, t, o, ws, collected)
				if err != nil {
					return err
				}
				fr.Runs = append(fr.Runs, r)
				if r.Err != "" || r.Passed != (f.Expect == "pass") || len(r.Tampered) > 0 {
					fr.OK = false
				}
			}
			return nil
		}()
		if err != nil {
			return nil, err
		}
		out = append(out, fr)
	}
	return out, nil
}

// imageCollect gives a fixture the task's collect paths as the oracle's
// image has them, in directories beside the workspace ws (ws.collect-N,
// for the caller to remove): the fixture's files are laid over them.
func (e *Env) imageCollect(ctx context.Context, t *Task, o *Oracle, ws string) (map[string]string, error) {
	if len(t.Workspace.Collect) == 0 {
		return nil, nil
	}
	out := map[string]string{}
	spec := docker.Spec{
		Image: o.Image, Cmd: []string{"/bin/sh", "-c", ":"}, User: e.user(), Network: "none",
		Collect: map[string]string{}, Labels: map[string]string{"automaticum": "fixture"},
	}
	for i, c := range t.Workspace.Collect {
		dir := fmt.Sprintf("%s.collect-%d", ws, i)
		if err := os.Mkdir(dir, 0o755); err != nil {
			return nil, err
		}
		out[c], spec.Collect[c] = dir, dir
	}
	r, err := e.Exec.Run(ctx, spec, 5*time.Minute, io.Discard, io.Discard, nil)
	if err == nil {
		err = r.CollectErr
	}
	if err != nil {
		return nil, fmt.Errorf("task: the collect paths of %s from %s: %w", t.Name(), o.Image, err)
	}
	return out, nil
}

// limitedBuffer keeps at most max bytes and remembers that more came.
type limitedBuffer struct {
	bytes.Buffer
	max       int
	truncated bool
}

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if room := b.max - b.Len(); len(p) > room {
		b.truncated = true
		if room > 0 {
			b.Buffer.Write(p[:room])
		}
		return len(p), nil
	}
	return b.Buffer.Write(p)
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	// The mode asked for, whatever the process's umask.
	return os.Chmod(dst, mode)
}

// copyTree copies the files of src into the existing directory dst. Links
// are copied as links and never followed; anything that is neither a file,
// a directory nor a link is left out.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		r, _ := filepath.Rel(src, p)
		if r == "." {
			return nil
		}
		target := filepath.Join(dst, r)
		info, err := d.Info()
		if err != nil {
			return err
		}
		switch {
		case d.IsDir():
			return os.MkdirAll(target, 0o755)
		case d.Type()&fs.ModeSymlink != 0:
			link, err := os.Readlink(p)
			if err != nil {
				return err
			}
			return os.Symlink(link, target)
		case d.Type().IsRegular():
			return copyFile(p, target, info.Mode().Perm()|0o444)
		}
		return nil
	})
}

// Proof is the record that a task's primary oracle was proven against its
// fixtures (060 §3). It is kept by the task's hash, so any change to the
// task, its oracle or its fixtures makes it void.
type Proof struct {
	Task     string    `json:"task"`
	Hash     string    `json:"hash"`
	Fixtures int       `json:"fixtures"`
	Repeats  int       `json:"repeats"`
	At       time.Time `json:"at"`
}

func (e *Env) proofPath(t *Task) string {
	return filepath.Join(e.Artefacts, "proven", t.Hash+".json")
}

// RecordProof writes that the oracle of this task, as it is now, was proven.
func (e *Env) RecordProof(t *Task, fixtures, repeats int) error {
	b, _ := json.MarshalIndent(Proof{Task: t.Name(), Hash: t.Hash, Fixtures: fixtures, Repeats: repeats, At: time.Now().UTC()}, "", "  ")
	if err := os.MkdirAll(filepath.Dir(e.proofPath(t)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(e.proofPath(t), append(b, '\n'), 0o644)
}

// Proven returns the record for this task as it is now, or nil.
func (e *Env) Proven(t *Task) *Proof {
	b, err := os.ReadFile(e.proofPath(t))
	if err != nil {
		return nil
	}
	var p Proof
	if json.Unmarshal(b, &p) != nil || p.Hash != t.Hash {
		return nil
	}
	return &p
}
