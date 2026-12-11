package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const armsDir = "../../examples/config/arms"

func TestRepositoryArms(t *testing.T) {
	// base is a template: it loads, and as an arm it would miss exactly
	// what each real arm must state for itself.
	base, err := LoadArm(armsDir, "base")
	if err != nil || !base.Template {
		t.Fatalf("base: %+v, %v", base, err)
	}
	ae := &ArmError{Arm: "base", Problems: base.Validate()}
	want := []string{"endpoint", "model.provider", "model.model", "model.context_window", "model.output_tokens", "thinking.owner", "sampler.owner"}
	for _, w := range want {
		found := false
		for _, p := range ae.Problems {
			found = found || strings.HasPrefix(p, w)
		}
		if !found {
			t.Errorf("base: no problem reported for %s; got %v", w, ae.Problems)
		}
	}
	if len(ae.Problems) != len(want) {
		t.Errorf("base: %d problems, want %d: %v", len(ae.Problems), len(want), ae.Problems)
	}

	stub, err := LoadArm(armsDir, "stub")
	if err != nil {
		t.Fatal(err)
	}
	if stub.Origins["agent.mistake_limit"] != "base" || stub.Origins["limits.wall_s"] != "stub" || stub.Origins["model.model"] != "stub" {
		t.Errorf("origins: %v", stub.Origins)
	}
	if *stub.Limits.WallS != 300 || *stub.Agent.MistakeLimit != 6 || len(stub.ID) != 64 {
		t.Errorf("stub resolved wrongly: %s", stub.Resolved())
	}
	if _, has := stub.Origins["extends"]; has {
		t.Error("extends is listed as a value")
	}
}

// arms writes arm files into a new directory.
func arms(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	base, err := os.ReadFile(filepath.Join(armsDir, "base.toml"))
	if err != nil {
		t.Fatal(err)
	}
	files["base"] = string(base)
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const good = `extends = "base"
endpoint = "e"
[model]
provider = "ollama"
model = "m:latest"
context_window = 96000
output_tokens = 0
[thinking]
owner = "arm"
enabled = true
effort = "xhigh"
[sampler]
owner = "arm"
name = "s1"
temperature = 0.8
repeat_last_n = 96
`

func TestArmValidation(t *testing.T) {
	if _, err := LoadArm(arms(t, map[string]string{"a": good}), "a"); err != nil {
		t.Fatalf("the good arm is refused: %v", err)
	}
	// Each case changes the good arm in one way and names a word the
	// refusal must contain.
	cases := []struct{ name, body, want string }{
		{"unknown field", good + "top_pp = 1.0\n", "unknown fields: sampler.top_pp (from a)"},
		{"unknown table", good + "[gaurds.tool_intent]\nenabled = true\n", "unknown fields"},
		{"sampler owner unstated", strings.Replace(good, "owner = \"arm\"\nname", "name", 1), "sampler.owner must be"},
		{"thinking owner unstated", strings.Replace(good, "owner = \"arm\"\nenabled", "enabled", 1), "thinking.owner must be"},
		{"tag owner with values", strings.Replace(good, "owner = \"arm\"\nname", "owner = \"tag\"\nname", 1), "must not state a sampler"},
		{"arm owner without values", strings.Replace(good, "temperature = 0.8\nrepeat_last_n = 96\n", "", 1), "no sampler value is stated"},
		{"sampler without a name", strings.Replace(good, "name = \"s1\"\n", "", 1), "sampler.name is not stated"},
		{"bad effort", strings.Replace(good, "xhigh", "extreme", 1), "thinking.effort"},
		{"thinking off with effort", strings.Replace(good, "enabled = true\neffort", "enabled = false\neffort", 1), "thinking is off"},
		{"guard unstated", good + "[guards.tool_intent]\n", ""}, // restating the table changes nothing
		{"escalation on", good + "[agent]\nescalation = true\n", "not supported yet"},
		{"approval other", good + "[agent]\napproval = \"ask\"\n", "agent.approval"},
		{"mistake limit zero", good + "[agent]\nmistake_limit = 0\n", "no way to switch it off"},
		{"bad extension kind", good + "[agent]\nconfig_extensions = [\"rulez\"]\n", "config_extensions"},
		{"loop detection off with numbers", good + "[guards.loop_detection]\nenabled = false\nsoft = 3\n", "soft and hard must not be stated"},
		{"compaction off with settings", good + "[compaction]\nenabled = false\ncouncil = true\n", "its other settings must not be stated"},
		{"task progress off with interval", good + "[agent.task_progress]\nenabled = false\ninterval = 2\n", "interval must not be stated"},
		{"protocol static without limits", good + "[protocol]\nmode = \"static\"\n", "protocol.max_changes"},
		{"bad release", good + "[harness]\nsdk_release = \"main\"\n", "harness.sdk_release"},
		{"no wall limit", good + "[limits]\nwall_s = 0\n", "limits.wall_s must be positive"},
		{"stop on loop signals", good + "[guards]\nstop_on = [\"loop_detection\", \"nudge.non_convergence\", \"reasoning_loop.removed\"]\n", ""},
		{"reasoning loop without its limit", good + "[guards.reasoning_loop]\nenabled = true\n", ""}, // the parent states it
		{"reasoning loop limit zero", good + "[guards.reasoning_loop]\nmax_consecutive_trips = 0\n", "max_consecutive_trips must be 1 or more"},
		{"reasoning loop off with a limit", good + "[guards.reasoning_loop]\nenabled = false\nmax_consecutive_trips = 5\n", "max_consecutive_trips must not be stated"},
		{"stop on the harness's repetition guard", good + "[guards]\nstop_on = [\"repetition_guard\"]\n", ""},
		{"a phase of the harness's guard", good + "[guards]\nstop_on = [\"repetition_guard.cut\"]\n", "has no phases"},
		{"stop on an unknown guard", good + "[guards]\nstop_on = [\"loop_detect\"]\n", "names no guard that announces"},
		{"stop on an unknown phase", good + "[guards]\nstop_on = [\"nudge.no_tools\"]\n", "nudge announces no_tool_call"},
	}
	for _, c := range cases {
		_, err := LoadArm(arms(t, map[string]string{"a": c.body}), "a")
		if c.want == "" {
			if err != nil {
				t.Errorf("%s: refused: %v", c.name, err)
			}
			continue
		}
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: want a refusal containing %q, got %v", c.name, c.want, err)
		}
	}
}

// An empty stop_on is left out of the resolved arm, so an arm keeps the
// identity it had before the field existed (D100); a list is in it.
func TestStopOnIdentity(t *testing.T) {
	dir := arms(t, map[string]string{"a": good, "b": good + "[guards]\nstop_on = [\"loop_detection\"]\n"})
	a, err := LoadArm(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(a.Resolved()), "stop_on") {
		t.Errorf("an empty stop_on is in the resolved arm: %s", a.Resolved())
	}
	b, err := LoadArm(dir, "b")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b.Resolved()), `"stop_on":["loop_detection"]`) || a.ID == b.ID {
		t.Errorf("stop_on is not part of the arm: %s", b.Resolved())
	}
}

// The language servers (D149): left out or off, an arm is the arm it was;
// on, it is another, and the diagnostics after edits stated on (the
// extension's way) are the same arm as left out, stated off another again.
func TestLSPIdentity(t *testing.T) {
	dir := arms(t, map[string]string{
		"plain": good,
		"off":   good + "[agent.lsp]\nenabled = false\ndiagnostics_after_edits = false\n",
		"on":    good + "[agent.lsp]\nenabled = true\n",
		"on2":   good + "[agent.lsp]\nenabled = true\ndiagnostics_after_edits = true\n",
		"quiet": good + "[agent.lsp]\nenabled = true\ndiagnostics_after_edits = false\n",
	})
	id := map[string]string{}
	for _, n := range []string{"plain", "off", "on", "on2", "quiet"} {
		a, err := LoadArm(dir, n)
		if err != nil {
			t.Fatal(n, err)
		}
		id[n] = a.ID
		if n == "plain" || n == "off" {
			if strings.Contains(string(a.Resolved()), "lsp") {
				t.Errorf("%s: the language servers off are in the resolved arm: %s", n, a.Resolved())
			}
		}
		if n == "on" && !strings.Contains(string(a.Resolved()), `"lsp":{"enabled":true}`) {
			t.Errorf("on: %s", a.Resolved())
		}
	}
	if id["plain"] != id["off"] || id["on"] != id["on2"] || id["plain"] == id["on"] || id["on"] == id["quiet"] {
		t.Errorf("identities: %v", id)
	}
}

// The browser (D150): left out or off, an arm is the arm it was; on, another.
func TestBrowserIdentity(t *testing.T) {
	dir := arms(t, map[string]string{
		"plain": good,
		"off":   good + "[agent.browser]\nenabled = false\n",
		"on":    good + "[agent.browser]\nenabled = true\n",
	})
	id := map[string]string{}
	for _, n := range []string{"plain", "off", "on"} {
		a, err := LoadArm(dir, n)
		if err != nil {
			t.Fatal(n, err)
		}
		id[n] = a.ID
		if n != "on" && strings.Contains(string(a.Resolved()), "browser") {
			t.Errorf("%s: %s", n, a.Resolved())
		}
		if n == "on" && !strings.Contains(string(a.Resolved()), `"browser":{"enabled":true}`) {
			t.Errorf("on: %s", a.Resolved())
		}
	}
	if id["plain"] != id["off"] || id["plain"] == id["on"] {
		t.Errorf("identities: %v", id)
	}
}

// The prompt template (D155): "auto" changes the identity only of an arm
// whose provider the SDK asks for the model's family (Ollama, xOllama); any
// other choice is the arm's; a custom file is its content, not its name.
func TestPromptTemplateIdentity(t *testing.T) {
	other := strings.Replace(good, `provider = "ollama"`, `provider = "openai"`, 1)
	dir := arms(t, map[string]string{
		"plain":        good,
		"auto":         good + "[agent.prompt_template]\nuse = \"auto\"\n",
		"other":        other,
		"other_auto":   other + "[agent.prompt_template]\nuse = \"auto\"\n",
		"default":      good + "[agent.prompt_template]\nuse = \"default\"\n",
		"qwen":         good + "[agent.prompt_template]\nuse = \"qwen\"\n",
		"custom":       good + "[agent.prompt_template]\nuse = \"custom\"\nfile = \"templates/mine.md\"\n",
		"custom_copy":  good + "[agent.prompt_template]\nuse = \"custom\"\nfile = \"templates/copy.md\"\n",
		"custom_other": good + "[agent.prompt_template]\nuse = \"custom\"\nfile = \"templates/other.md\"\n",
	})
	tdir := filepath.Join(filepath.Dir(dir), "templates")
	os.MkdirAll(tdir, 0o755)
	body := "---\nname: mine\n---\n# system\nBe brief.\n"
	os.WriteFile(filepath.Join(tdir, "mine.md"), []byte(body), 0o644)
	os.WriteFile(filepath.Join(tdir, "copy.md"), []byte(body), 0o644)
	os.WriteFile(filepath.Join(tdir, "other.md"), []byte(body+"More.\n"), 0o644)
	id := map[string]string{}
	res := map[string]string{}
	for _, n := range []string{"plain", "auto", "other", "other_auto", "default", "qwen", "custom", "custom_copy", "custom_other"} {
		a, err := LoadArm(dir, n)
		if err != nil {
			t.Fatal(n, err)
		}
		id[n], res[n] = a.ID, string(a.Resolved())
	}
	if !strings.Contains(res["plain"], `"prompt_template":{"use":"auto"}`) {
		t.Errorf("an Ollama arm left alone resolves to auto: %s", res["plain"])
	}
	if strings.Contains(res["other"], "prompt_template") || strings.Contains(res["other_auto"], "prompt_template") {
		t.Errorf("auto on a provider nobody asks is the arm it was: %s", res["other_auto"])
	}
	if !strings.Contains(res["custom"], `"text":"---\nname: mine`) || !strings.Contains(res["custom"], `"file_name":"mine.md"`) || !strings.Contains(res["custom"], `"sha256":"`) {
		t.Errorf("custom: %s", res["custom"])
	}
	if strings.Contains(res["custom"], "templates/mine.md") {
		t.Errorf("the path is not the arm's: %s", res["custom"])
	}
	same := [][2]string{{"plain", "auto"}, {"other", "other_auto"}, {"custom", "custom_copy"}}
	for _, p := range same {
		if id[p[0]] != id[p[1]] {
			t.Errorf("%s and %s should be one arm", p[0], p[1])
		}
	}
	differ := [][2]string{{"plain", "default"}, {"plain", "qwen"}, {"default", "qwen"}, {"plain", "custom"}, {"custom", "custom_other"}}
	for _, p := range differ {
		if id[p[0]] == id[p[1]] {
			t.Errorf("%s and %s should be two arms", p[0], p[1])
		}
	}
	a, _ := LoadArm(dir, "custom")
	if v := Values(a); v["agent.prompt_template.sha256"] == "" || v["agent.prompt_template.text"] != "" {
		t.Errorf("values show a custom template by its sha256: %v", v)
	}
	b, _ := LoadArm(dir, "custom_other")
	if d := strings.Join(Diff(a, b), "\n"); !strings.Contains(d, "agent.prompt_template.sha256") || strings.Contains(d, "Be brief") {
		t.Errorf("diff: %s", d)
	}
}

func TestPromptTemplateValidation(t *testing.T) {
	dir := arms(t, map[string]string{
		"nofile":  good + "[agent.prompt_template]\nuse = \"custom\"\n",
		"strayf":  good + "[agent.prompt_template]\nuse = \"qwen\"\nfile = \"x.md\"\n",
		"badname": good + "[agent.prompt_template]\nuse = \"../qwen\"\n",
		"missing": good + "[agent.prompt_template]\nuse = \"custom\"\nfile = \"templates/none.md\"\n",
	})
	for n, want := range map[string]string{
		"nofile":  "agent.prompt_template.file (use is \"custom\") is not stated",
		"strayf":  "agent.prompt_template.file is stated: use must be \"custom\"",
		"badname": `agent.prompt_template.use "../qwen"`,
		"missing": "agent.prompt_template.file: open",
	} {
		_, err := LoadArm(dir, n)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", n, err, want)
		}
	}
}

// Templates left out of "auto" (D157): normalised, the arm's on any
// provider, empty the arm it was; never default, never with a forced use.
func TestPromptTemplateDisabled(t *testing.T) {
	other := strings.Replace(good, `provider = "ollama"`, `provider = "openai"`, 1)
	dir := arms(t, map[string]string{
		"plain":    good,
		"empty":    good + "[agent.prompt_template]\nuse = \"auto\"\ndisabled = []\n",
		"qwen_off": good + "[agent.prompt_template]\ndisabled = [\"Qwen\", \"gemma\", \"qwen \"]\n",
		"same":     good + "[agent.prompt_template]\nuse = \"auto\"\ndisabled = [\"gemma\", \"qwen\"]\n",
		"other":    other + "[agent.prompt_template]\ndisabled = [\"claude\"]\n",
		"default":  good + "[agent.prompt_template]\ndisabled = [\"default\"]\n",
		"forced":   good + "[agent.prompt_template]\nuse = \"qwen\"\ndisabled = [\"gemma\"]\n",
		"badname":  good + "[agent.prompt_template]\ndisabled = [\"../x\"]\n",
	})
	load := func(n string) *Arm {
		a, err := LoadArm(dir, n)
		if err != nil {
			t.Fatal(n, err)
		}
		return a
	}
	plain, empty, off, same, oth := load("plain"), load("empty"), load("qwen_off"), load("same"), load("other")
	if plain.ID != empty.ID {
		t.Errorf("an empty list is the arm it was")
	}
	if !strings.Contains(string(off.Resolved()), `"prompt_template":{"disabled":["gemma","qwen"],"use":"auto"}`) {
		t.Errorf("normalised: %s", off.Resolved())
	}
	if off.ID != same.ID || off.ID == plain.ID {
		t.Errorf("the same set is one arm, another set another")
	}
	if !strings.Contains(string(oth.Resolved()), `"prompt_template":{"disabled":["claude"],"use":"auto"}`) {
		t.Errorf("on a provider nobody asks, a set left out is still the arm's: %s", oth.Resolved())
	}
	for n, want := range map[string]string{
		"default": "agent.prompt_template.disabled names default",
		"forced":  "agent.prompt_template.disabled is stated: use must be \"auto\"",
		"badname": `agent.prompt_template.disabled "../x"`,
	} {
		if _, err := LoadArm(dir, n); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", n, err, want)
		}
	}
}

// The reasoning-loop limit is stated in every arm (D108). The SDK's own 3
// leaves the arm's identity as it was; any other number is part of it.
func TestReasoningLoopLimitIdentity(t *testing.T) {
	dir := arms(t, map[string]string{"a": good, "b": good + "[guards.reasoning_loop]\nmax_consecutive_trips = 5\n"})
	a, err := LoadArm(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	if n := a.Guards.ReasoningLoop.MaxConsecutiveTrips; n == nil || *n != 3 {
		t.Fatalf("the base does not state the SDK's 3: %v", n)
	}
	if strings.Contains(string(a.Resolved()), "max_consecutive_trips") {
		t.Errorf("the SDK's own limit is in the resolved arm: %s", a.Resolved())
	}
	b, err := LoadArm(dir, "b")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b.Resolved()), `"max_consecutive_trips":5`) || a.ID == b.ID {
		t.Errorf("another limit is not part of the arm: %s", b.Resolved())
	}
}

// How much earlier reasoning goes back in the history is stated in every
// arm (D103). "auto" with inlining is what the SDK does when told nothing,
// so it leaves the arm's identity as it was; any other choice is part of it.
func TestReasoningHistory(t *testing.T) {
	dir := arms(t, map[string]string{
		"a":   good,
		"b":   strings.Replace(good, "[thinking]\n", "[thinking]\nreasoning_history = \"all\"\n", 1),
		"c":   strings.Replace(good, "[thinking]\n", "[thinking]\nreasoning_inline = false\n", 1),
		"bad": strings.Replace(good, "[thinking]\n", "[thinking]\nreasoning_history = \"some\"\n", 1),
	})
	a, err := LoadArm(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(a.Resolved()), "reasoning_history") || strings.Contains(string(a.Resolved()), "reasoning_inline") {
		t.Errorf("auto with inlining is in the resolved arm: %s", a.Resolved())
	}
	b, err := LoadArm(dir, "b")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b.Resolved()), `"reasoning_history":"all"`) || a.ID == b.ID {
		t.Errorf("reasoning_history is not part of the arm: %s", b.Resolved())
	}
	c, err := LoadArm(dir, "c")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(c.Resolved()), `"reasoning_inline":false`) || a.ID == c.ID {
		t.Errorf("reasoning_inline is not part of the arm: %s", c.Resolved())
	}
	if _, err := LoadArm(dir, "bad"); err == nil || !strings.Contains(err.Error(), "auto, all, last, none") {
		t.Errorf("an unknown reasoning_history: %v", err)
	}
}

// Without the parent, every guard and compaction setting is reported: none
// has a default.
func TestNothingIsDefaulted(t *testing.T) {
	bare := strings.Replace(good, "extends = \"base\"\n", "", 1)
	_, err := LoadArm(arms(t, map[string]string{"a": bare}), "a")
	var ae *ArmError
	if !errors.As(err, &ae) {
		t.Fatalf("got %v", err)
	}
	all := strings.Join(ae.Problems, "\n")
	for _, w := range []string{
		"guards.loop_detection.enabled", "guards.reasoning_loop.enabled", "guards.reasoning_repetition.enabled",
		"guards.strong_nudges.enabled", "guards.tool_intent.enabled", "guards.stale_read_rewrites.enabled",
		"guards.edit_verification", "compaction.enabled", "protocol.mode", "agent.checkpoints",
		"agent.task_progress.enabled", "agent.sub_agents.spawn", "agent.config_extensions", "agent.bundled_skills",
		"agent.escalation", "agent.mistake_limit", "agent.tool_result_cap", "agent.max_iterations", "limits.wall_s",
		"limits.idle_s", "harness.sdk_release", "agent.host_ide", "agent.mode",
		"thinking.reasoning_history", "thinking.reasoning_inline",
	} {
		if !strings.Contains(all, w) {
			t.Errorf("an arm that does not state %s was not told so", w)
		}
	}
}

func TestExtendsAndIdentity(t *testing.T) {
	child := "extends = \"a\"\n[sampler]\ntemperature = 0.2\n[guards.loop_detection]\nenabled = false\nsoft = 0\nhard = 0\n"
	dir := arms(t, map[string]string{"a": good, "b": child, "same": "extends = \"a\"\n", "loop1": "extends = \"loop2\"\n", "loop2": "extends = \"loop1\"\n"})
	a, err := LoadArm(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	same, err := LoadArm(dir, "same")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != same.ID {
		t.Error("two files that resolve to the same values are different arms")
	}
	if d := Diff(a, same); len(d) != 0 {
		t.Errorf("diff of equal arms: %v", d)
	}
	// A child that switches a guard off and states its numbers in the same
	// file has made a mistake.
	if _, err := LoadArm(dir, "b"); err == nil || !strings.Contains(err.Error(), "soft and hard must not be stated") {
		t.Errorf("b: %v", err)
	}
	// A child that only switches it off drops what the parent configured
	// under it, and the resolved arm no longer carries those values.
	off := "extends = \"a\"\n[guards.loop_detection]\nenabled = false\n[compaction]\nenabled = false\n[sampler]\nowner = \"tag\"\n[thinking]\nowner = \"tag\"\n[agent.task_progress]\nenabled = false\n"
	dir2 := arms(t, map[string]string{"a": good, "off": off})
	o, err := LoadArm(dir2, "off")
	if err != nil {
		t.Fatalf("switching features off in a child: %v", err)
	}
	if o.Guards.LoopDetection.Soft != nil || o.Compaction.Strategy != "" || o.Sampler.Temperature != nil || o.Sampler.Name != "" ||
		o.Thinking.Effort != "" || o.Thinking.Enabled != nil || o.Agent.TaskProgress.Interval != nil {
		t.Errorf("inherited settings survived their switch: %s", o.Resolved())
	}
	if _, has := o.Origins["sampler.temperature"]; has {
		t.Error("a dropped value still has an origin")
	}
	if _, err := LoadArm(dir, "loop1"); err == nil || !strings.Contains(err.Error(), "extends itself") {
		t.Errorf("a cycle: %v", err)
	}
	if _, err := LoadArm(dir, "missing"); err == nil {
		t.Error("an arm that does not exist loaded")
	}

	other := strings.Replace(good, "temperature = 0.8", "temperature = 0.2", 1)
	dir = arms(t, map[string]string{"a": good, "c": other})
	a, _ = LoadArm(dir, "a")
	c, err := LoadArm(dir, "c")
	if err != nil {
		t.Fatal(err)
	}
	d := Diff(a, c)
	if len(d) != 1 || d[0] != "sampler.temperature: 0.8 -> 0.2" {
		t.Errorf("diff: %v", d)
	}
	if a.ID == c.ID {
		t.Error("arms that differ have one identity")
	}
}

func local(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	for name, body := range files {
		p := filepath.Join(dir, name)
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func TestLocal(t *testing.T) {
	if _, err := LoadLocal("../../examples/config"); err != nil {
		t.Fatalf("the example configuration does not load: %v", err)
	}
	daemon := "data_root = \"/data\"\nfree_floor_gb = 10\nrepo = \"/repo\"\n"
	lane := "host = \"h\"\nendpoints = [\"e\"]\ncpus = 2\nmemory_gb = 4\npids = 256\n"
	ep := "kind = \"ollama\"\nbase_url = \"http://10.0.0.1:11434\"\nhost = \"h\"\ncapacity = 1\n"
	ok := map[string]string{"automaticum.toml": daemon, "lanes/l.toml": lane, "endpoints/e.toml": ep, "token": strings.Repeat("x", 40) + "\n"}
	l, err := LoadLocal(local(t, ok))
	if err != nil {
		t.Fatal(err)
	}
	if l.Lanes["l"].User != "1000:1000" || l.Daemon.Listen != "127.0.0.1:7411" {
		t.Errorf("defaults: %+v %+v", l.Lanes["l"], l.Daemon)
	}
	if l.Endpoints["e"].Price != nil {
		t.Errorf("an endpoint without [price] is priced: %+v", l.Endpoints["e"].Price)
	}
	priced, err := LoadLocal(local(t, map[string]string{"automaticum.toml": daemon, "lanes/l.toml": lane, "token": strings.Repeat("x", 40) + "\n",
		"endpoints/e.toml": ep + "[price]\ncurrency = \"EUR\"\ninput_per_mtok = 2\ncached_input_per_mtok = 0.5\noutput_per_mtok = 8\n"}))
	if err != nil || priced.Endpoints["e"].Price == nil || *priced.Endpoints["e"].Price != (Price{Currency: "EUR", Input: 2, CachedInput: 0.5, Output: 8}) {
		t.Errorf("price: %v %+v", err, priced)
	}
	if tok, err := l.Token(); err != nil || len(tok) != 40 {
		t.Errorf("token: %q, %v", tok, err)
	}
	change := func(name, body string) map[string]string {
		m := map[string]string{}
		for k, v := range ok {
			m[k] = v
		}
		m[name] = body
		return m
	}
	cases := map[string]map[string]string{
		"unknown field":           change("lanes/l.toml", lane+"gpus = 1\n"),
		"lane as root":            change("lanes/l.toml", lane+"user = \"0:0\"\n"),
		"lane without limits":     change("lanes/l.toml", "host = \"h\"\nendpoints = [\"e\"]\n"),
		"unknown endpoint":        change("lanes/l.toml", strings.Replace(lane, "\"e\"", "\"nope\"", 1)),
		"all interfaces":          change("endpoints/e.toml", strings.Replace(ep, "10.0.0.1", "0.0.0.0", 1)),
		"bad kind":                change("endpoints/e.toml", strings.Replace(ep, "ollama", "magic", 1)),
		"relative data root":      change("automaticum.toml", strings.Replace(daemon, "/data", "data", 1)),
		"no free floor":           change("automaticum.toml", strings.Replace(daemon, "free_floor_gb = 10\n", "", 1)),
		"price, no currency":      change("endpoints/e.toml", ep+"[price]\ninput_per_mtok = 1\n"),
		"price below zero":        change("endpoints/e.toml", ep+"[price]\ncurrency = \"EUR\"\noutput_per_mtok = -1\n"),
		"price, unknown key":      change("endpoints/e.toml", ep+"[price]\ncurrency = \"EUR\"\nper_request = 1\n"),
		"archive age, no archive": change("automaticum.toml", daemon+"archive_after_days = 30\n"),
		"archive age below zero":  change("automaticum.toml", daemon+"archive_root = \"/archive\"\narchive_after_days = -1\n"),
		"cpuset, words":           change("lanes/l.toml", lane+"cpuset = \"all\"\n"),
		"cpuset, falling range":   change("lanes/l.toml", lane+"cpuset = \"15-0\"\n"),
		"hook, both":              change("endpoints/e.toml", ep+"[on_pause]\ncommand = [\"x\"]\nurl = \"http://h/x\"\n"),
		"hook, neither":           change("endpoints/e.toml", ep+"[on_pause]\ntimeout_s = 5\n"),
		"hook, bad url":           change("endpoints/e.toml", ep+"[on_resume]\nurl = \"ftp://h/x\"\n"),
		"hook, bad method":        change("endpoints/e.toml", ep+"[on_resume]\nurl = \"http://h/x\"\nmethod = \"FETCH\"\n"),
		"hook, body without url":  change("endpoints/e.toml", ep+"[on_pause]\ncommand = [\"x\"]\nbody = \"{}\"\n"),
		"hook, ready on pause":    change("endpoints/e.toml", ep+"[on_pause]\ncommand = [\"x\"]\nready_timeout_s = 60\n"),
		"hook, negative timeout":  change("endpoints/e.toml", ep+"[on_pause]\ncommand = [\"x\"]\ntimeout_s = -1\n"),
		"hook, unknown key":       change("endpoints/e.toml", ep+"[on_pause]\nscript = \"x\"\n"),
	}
	// An endpoint's pause and resume hooks (D162): a command, or a request.
	if l, err := LoadLocal(local(t, change("endpoints/e.toml", ep+"[on_pause]\ncommand = [\"systemctl\", \"stop\", \"vllm\"]\n[on_resume]\nurl = \"http://127.0.0.1:9000/start\"\nbody = \"{}\"\nheaders = { X-Token = \"t\" }\nready_timeout_s = 900\n"))); err != nil {
		t.Errorf("hooks: %v", err)
	} else if e := l.Endpoints["e"]; e.OnPause.Describe() != "systemctl stop vllm" || e.OnResume.Describe() != "POST http://127.0.0.1:9000/start" ||
		e.OnPause.Timeout() != DefaultHookTimeoutS*time.Second || e.OnResume.ReadyTimeout() != 900*time.Second || e.OnResume.Headers["X-Token"] != "t" {
		t.Errorf("hooks: %+v %+v", e.OnPause, e.OnResume)
	}
	// A lane pinned to host CPUs (D160).
	if l, err := LoadLocal(local(t, change("lanes/l.toml", lane+"cpuset = \"0-15\"\n"))); err != nil || l.Lanes["l"].Cpuset != "0-15" {
		t.Errorf("cpuset: %v", err)
	}
	if l, err := LoadLocal(local(t, change("automaticum.toml", daemon+"archive_root = \"/archive\"\narchive_after_days = 30\n"))); err != nil || l.Daemon.ArchiveAfterDays != 30 {
		t.Errorf("archive age: %v", err)
	}
	for name, files := range cases {
		if _, err := LoadLocal(local(t, files)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	// A token others can read, or a short one, is refused.
	dir := local(t, ok)
	os.Chmod(filepath.Join(dir, "token"), 0o644)
	l, _ = LoadLocal(dir)
	if _, err := l.Token(); err == nil {
		t.Error("a world-readable token was accepted")
	}
	dir = local(t, change("token", "short\n"))
	l, _ = LoadLocal(dir)
	if _, err := l.Token(); err == nil {
		t.Error("a short token was accepted")
	}
}

func TestTemplate(t *testing.T) {
	dir := t.TempDir()
	write := func(name, body string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".toml"), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("parent", "template = true\n[agent]\nmode = \"act\"\n")
	write("child", "extends = \"parent\"\n")
	p, err := LoadArm(dir, "parent")
	if err != nil || !p.Template || p.ID != "" {
		t.Fatalf("template: %+v, %v", p, err)
	}
	// The mark is not inherited: the child is a real arm and must be whole.
	c, err := LoadArm(dir, "child")
	var ae *ArmError
	if !errors.As(err, &ae) {
		t.Fatalf("child of a template loaded without its own values: %+v, %v", c, err)
	}
	if _, err := LoadArms(dir); err == nil {
		t.Fatal("LoadArms accepted an incomplete arm")
	}
	os.Remove(filepath.Join(dir, "child.toml"))
	all, err := LoadArms(dir)
	if err != nil || len(all) != 0 {
		t.Fatalf("LoadArms returned a template: %v, %v", all, err)
	}
}

// An arm that accepts a model reload or a model partly on the GPU is
// another arm; one that states nothing keeps its identity (D73).
func TestAccepts(t *testing.T) {
	dir := arms(t, map[string]string{"a": good, "reload": "extends = \"a\"\n[accepts]\nmodel_reload = true\n", "none": "extends = \"a\"\n[accepts]\nmodel_reload = false\n"})
	a, err := LoadArm(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	reload, err := LoadArm(dir, "reload")
	if err != nil {
		t.Fatal(err)
	}
	none, err := LoadArm(dir, "none")
	if err != nil {
		t.Fatal(err)
	}
	if !reload.Accepts.ModelReload || reload.Accepts.PartialGPU || reload.ID == a.ID {
		t.Errorf("an arm that accepts a reload: %+v, same identity %v", reload.Accepts, reload.ID == a.ID)
	}
	if none.ID != a.ID || strings.Contains(string(a.Resolved()), "accepts") {
		t.Errorf("an arm that accepts nothing changed identity, or says so: %s", a.Resolved())
	}
}

// An arm's required lane labels are in the resolved arm but not its
// identity: placement is not what is measured (D122).
func TestRequiresNotIdentity(t *testing.T) {
	dir := arms(t, map[string]string{"a": good, "b": "requires = [\"gpu=a\"]\n" + good, "c": "requires = [\"gpu\"]\n" + good})
	a, err := LoadArm(dir, "a")
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadArm(dir, "b")
	if err != nil {
		t.Fatal(err)
	}
	if a.ID != b.ID || len(b.Requires) != 1 || !strings.Contains(string(b.Resolved()), `"requires":["gpu=a"]`) {
		t.Errorf("requires: ids %s %s, %s", a.ID, b.ID, b.Resolved())
	}
	c, _ := LoadArm(dir, "c")
	if c != nil && len(c.Validate()) == 0 {
		t.Error("a label without = was accepted")
	}
}

// The daemon keeps only the token's hash (010 §5): token_file holds the
// token or "sha256:<hex>", and the CLI's plain token comes from
// client_token_file when token_file holds the hash.
func TestTokenHash(t *testing.T) {
	daemon := "data_root = \"/data\"\nfree_floor_gb = 10\nrepo = \"/repo\"\n"
	tok := strings.Repeat("t", 40)
	with := func(files map[string]string) map[string]string {
		files["lanes/l.toml"] = "host = \"h\"\nendpoints = [\"e\"]\ncpus = 2\nmemory_gb = 4\npids = 256\n"
		files["endpoints/e.toml"] = "kind = \"ollama\"\nbase_url = \"http://10.0.0.1:11434\"\nhost = \"h\"\ncapacity = 1\n"
		return files
	}
	plain, err := LoadLocal(local(t, with(map[string]string{"automaticum.toml": daemon, "token": tok + "\n"})))
	if err != nil {
		t.Fatal(err)
	}
	if h, err := plain.TokenHash(); err != nil || h != HashToken(tok) {
		t.Errorf("plain file: %q %v", h, err)
	}
	if c, err := plain.Token(); err != nil || c != tok {
		t.Errorf("plain client: %q %v", c, err)
	}

	hashed := map[string]string{"automaticum.toml": daemon, "token": "sha256:" + strings.ToUpper(HashToken(tok)) + "\n"}
	l, err := LoadLocal(local(t, with(hashed)))
	if err != nil {
		t.Fatal(err)
	}
	if h, err := l.TokenHash(); err != nil || h != HashToken(tok) {
		t.Errorf("hashed file: %q %v", h, err)
	}
	if _, err := l.Token(); err == nil || !strings.Contains(err.Error(), "client_token_file") {
		t.Errorf("a hash given to the CLI: %v", err)
	}
	hashed["automaticum.toml"] = daemon + "client_token_file = \"client-token\"\n"
	hashed["client-token"] = tok + "\n"
	l, _ = LoadLocal(local(t, with(hashed)))
	if c, err := l.Token(); err != nil || c != tok {
		t.Errorf("client file: %q %v", c, err)
	}

	bad, _ := LoadLocal(local(t, with(map[string]string{"automaticum.toml": daemon, "token": "sha256:" + strings.Repeat("z", 64) + "\n"})))
	if _, err := bad.TokenHash(); err == nil {
		t.Error("a hash that is not hex was accepted")
	}
}

func TestValidCpuset(t *testing.T) {
	for s, want := range map[string]bool{
		"0": true, "0-15": true, "0-3,8,10-11": true, "16-31": true,
		"": false, "all": false, "15-0": false, "0-": false, "-3": false, "0,,1": false, " 0-3": false, "01": false, "0-3 ": false,
	} {
		if ValidCpuset(s) != want {
			t.Errorf("%q: %v", s, !want)
		}
	}
}

// The thinking budget message (D164) is the arm's thinking: stated only
// when the arm owns thinking and it is on, never blank, part of the arm's
// identity when stated and absent from it when not.
func TestThinkingBudgetMessage(t *testing.T) {
	own := good
	tagged := strings.Replace(good, "owner = \"arm\"\nenabled = true\neffort = \"xhigh\"\n", "owner = \"tag\"\n", 1)
	off := strings.Replace(good, "enabled = true\neffort = \"xhigh\"\n", "enabled = false\n", 1)
	dir := arms(t, map[string]string{
		"own":   own,
		"msg":   strings.Replace(own, "[thinking]\n", "[thinking]\nbudget_message = \"Answer now.\"\n", 1),
		"blank": strings.Replace(own, "[thinking]\n", "[thinking]\nbudget_message = \"  \"\n", 1),
		"tag":   strings.Replace(tagged, "[thinking]\n", "[thinking]\nbudget_message = \"Answer now.\"\n", 1),
		"off":   strings.Replace(off, "[thinking]\n", "[thinking]\nbudget_message = \"x\"\n", 1),
	})
	a, err := LoadArm(dir, "own")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(a.Resolved()), "budget_message") {
		t.Errorf("no message, yet it is in the resolved arm: %s", a.Resolved())
	}
	b, err := LoadArm(dir, "msg")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b.Resolved()), `"budget_message":"Answer now."`) || a.ID == b.ID {
		t.Errorf("the message is not part of the arm: %s", b.Resolved())
	}
	for name, want := range map[string]string{"blank": "only blanks", "tag": "must not state thinking values", "off": "thinking is off"} {
		if _, err := LoadArm(dir, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// The plugin's settings an arm states since D164: refused where the SDK or
// the provider does not take them, absent from the identity when left out.
func TestPluginSettings(t *testing.T) {
	xo := strings.Replace(good, `provider = "ollama"`, `provider = "xollama"`, 1)
	llama := strings.Replace(good, `provider = "ollama"`, `provider = "opencoti"`, 1)
	full := xo + `[agent]
tool_result_format = "json"
read_limit = 12000
language = "de"
[agent.notices]
enabled = true
think_steps = [50, 90]
think_templates = ["{{pct}}%"]
[compaction]
summary_prompt = "replay"
capped_thinking_prompt = "capped"
`
	full = strings.Replace(full, "context_window = 96000\n", "context_window = 96000\nrequest_timeout_s = 900\n", 1)
	full = strings.Replace(full, "[thinking]\n", "[thinking]\nlevel = \"high\"\n", 1)
	full = strings.Replace(full, "repeat_last_n = 96\n", "repeat_last_n = 96\nnum_keep = 256\nnum_gpu = 99\n", 1)
	dir := arms(t, map[string]string{
		"plain":       good,
		"full":        full,
		"timeout":     strings.Replace(llama, "context_window = 96000\n", "context_window = 96000\nrequest_timeout_s = 900\n", 1),
		"numgpu":      strings.Replace(llama, "repeat_last_n = 96\n", "repeat_last_n = 96\nnum_gpu = 99\n", 1),
		"format":      good + "[agent]\ntool_result_format = \"xml\"\n",
		"readlimit":   good + "[agent]\nread_limit = -1\n",
		"language":    good + "[agent]\nlanguage = \"nl\"\n",
		"notices":     good + "[agent.notices]\nenabled = true\n",
		"steps":       xo + "[agent.notices]\nthink_steps = [0, 100]\n",
		"levelontag":  strings.Replace(good, "owner = \"arm\"\nenabled = true\neffort = \"xhigh\"\n", "owner = \"tag\"\nlevel = \"high\"\n", 1),
		"numkeepopen": strings.Replace(llama, "repeat_last_n = 96\n", "repeat_last_n = 96\nnum_keep = 64\n", 1),
	})
	plain, err := LoadArm(dir, "plain")
	if err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"request_timeout_s", "level", "num_keep", "tool_result_format", "read_limit", "language", "notices", "summary_prompt"} {
		if strings.Contains(string(plain.Resolved()), k) {
			t.Errorf("%s is in an arm that does not state it: %s", k, plain.Resolved())
		}
	}
	a, err := LoadArm(dir, "full")
	if err != nil {
		t.Fatalf("the plugin's settings are refused: %v", err)
	}
	for _, k := range []string{`"request_timeout_s":900`, `"level":"high"`, `"num_keep":256`, `"num_gpu":99`, `"tool_result_format":"json"`,
		`"read_limit":12000`, `"language":"de"`, `"think_steps":[50,90]`, `"summary_prompt":"replay"`, `"capped_thinking_prompt":"capped"`} {
		if !strings.Contains(string(a.Resolved()), k) {
			t.Errorf("%s is not part of the arm: %s", k, a.Resolved())
		}
	}
	if _, err := LoadArm(dir, "numkeepopen"); err != nil {
		t.Errorf("n_keep on llama-server: %v", err)
	}
	for name, want := range map[string]string{
		"timeout": "ollama and xollama only", "numgpu": "an Ollama option", "format": "not text or json", "readlimit": "must not be negative",
		"language": "not one of the plugin's", "notices": "opencoti and xOllama setting", "steps": "a step is from 1 to 99", "levelontag": "must not state thinking values",
	} {
		if _, err := LoadArm(dir, name); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
