// Package config loads automaticum's configuration: arms, lanes, endpoints
// and the daemon's own file (spec 030). Files are TOML. An unknown field is
// an error, never a silent default, and nothing is read from the environment.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// Arm is one fully stated configuration of model, provider and agent
// (spec 030 section 5). A pointer field is one the arm must state: nil after
// resolution is a validation error, because the SDK would otherwise choose
// (most of its guards are on when a field is left out).
type Arm struct {
	// Name is the file's name without its extension.
	Name string `toml:"-" json:"name"`
	// Extends names a parent arm whose values this one overrides.
	Extends string `toml:"extends" json:"-"`
	// Template marks an arm that only exists to be extended. It may leave
	// values unstated, is never run, and the mark is not inherited.
	Template bool `toml:"template" json:"-"`
	// Endpoint names an endpoint file. An arm never holds an address.
	Endpoint string `toml:"endpoint" json:"endpoint"`
	// Requires are the lane labels (key=value) the arm's runs need
	// (D122). Placement, not identity: the id leaves them out.
	Requires []string `toml:"requires" json:"requires,omitempty"`

	Model      Model      `toml:"model" json:"model"`
	Thinking   Thinking   `toml:"thinking" json:"thinking"`
	Sampler    Sampler    `toml:"sampler" json:"sampler"`
	Agent      Agent      `toml:"agent" json:"agent"`
	Guards     Guards     `toml:"guards" json:"guards"`
	Compaction Compaction `toml:"compaction" json:"compaction"`
	Protocol   Protocol   `toml:"protocol" json:"protocol"`
	Limits     ArmLimits  `toml:"limits" json:"limits"`
	Harness    Harness    `toml:"harness" json:"harness"`
	Accepts    Accepts    `toml:"accepts" json:"accepts,omitzero"`

	// Origins says, for every stated value, which arm file it came from.
	Origins map[string]string `toml:"-" json:"-"`
	// ID is the sha256 of the resolved content: two files that resolve to
	// the same values are the same arm.
	ID string `toml:"-" json:"-"`
}

// Model says what is asked of the endpoint.
type Model struct {
	Provider      string `toml:"provider" json:"provider"`
	Model         string `toml:"model" json:"model"`
	Digest        string `toml:"digest" json:"digest,omitempty"` // optional pin
	ContextWindow *int   `toml:"context_window" json:"context_window"`
	// OutputTokens is the output budget per request; 0 leaves it to the
	// SDK's own rule (three quarters of the window, capped).
	OutputTokens *int `toml:"output_tokens" json:"output_tokens"`
	// RequestTimeoutS is how long the SDK waits for a model request, as the
	// plugin's "Request Timeout": the provider configuration's timeoutMs,
	// which the SDK applies on Ollama and xOllama only. Left out, the SDK's
	// own 300 s (D164).
	RequestTimeoutS *int `toml:"request_timeout_s" json:"request_timeout_s,omitempty"`
}

// Thinking is who owns the thinking settings, and what they are.
type Thinking struct {
	// Owner is "tag" (send nothing; the model tag's own values apply) or
	// "arm" (send these and verify they were sent).
	Owner        string `toml:"owner" json:"owner"`
	Enabled      *bool  `toml:"enabled" json:"enabled,omitempty"`
	Effort       string `toml:"effort" json:"effort,omitempty"`
	BudgetTokens *int   `toml:"budget_tokens" json:"budget_tokens,omitempty"`
	// BudgetMessage is the text the server puts in the model's reasoning
	// when its thinking budget runs out, as the plugin's "Thinking budget
	// message": the SDK's sampling thinkBudgetMessage, sent to llama-server
	// and opencoti as reasoning_budget_message and to Ollama as
	// think_budget_message, and the text the SDK's capped-thinking and
	// struggle checks look for in a block (D164). Empty sends nothing: the
	// server's own, or the one the model tag declares, applies.
	BudgetMessage string `toml:"budget_message" json:"budget_message,omitempty"`
	// Level is the plugin's "Reasoning effort", the model's own thinking
	// level where its template states levels: the SDK's sampling
	// reasoningLevel, sent to Ollama as think: <level> and to an
	// OpenAI-compatible server as reasoning_effort. It is not the effort
	// above, which is the plugin's "Thinking budget" (D164).
	Level string `toml:"level" json:"level,omitempty"`
	// ReasoningHistory is how much of the model's earlier reasoning the SDK
	// sends back in the history: "auto" (the SDK measures what the
	// server's template does with it), "all", "last" or "none".
	// ReasoningInline lets "auto" fold the last block into the reply when
	// the template drops the reasoning field. Both are the client's,
	// whoever owns thinking (D103).
	ReasoningHistory string `toml:"reasoning_history" json:"reasoning_history,omitempty"`
	ReasoningInline  *bool  `toml:"reasoning_inline" json:"reasoning_inline,omitempty"`
}

// Sampler is who owns the sampler, its name and its values.
type Sampler struct {
	Owner            string   `toml:"owner" json:"owner"`
	Name             string   `toml:"name" json:"name,omitempty"`
	Temperature      *float64 `toml:"temperature" json:"temperature,omitempty"`
	TopP             *float64 `toml:"top_p" json:"top_p,omitempty"`
	TopK             *int     `toml:"top_k" json:"top_k,omitempty"`
	MinP             *float64 `toml:"min_p" json:"min_p,omitempty"`
	TypicalP         *float64 `toml:"typical_p" json:"typical_p,omitempty"`
	RepeatPenalty    *float64 `toml:"repeat_penalty" json:"repeat_penalty,omitempty"`
	RepeatLastN      *int     `toml:"repeat_last_n" json:"repeat_last_n,omitempty"`
	PresencePenalty  *float64 `toml:"presence_penalty" json:"presence_penalty,omitempty"`
	FrequencyPenalty *float64 `toml:"frequency_penalty" json:"frequency_penalty,omitempty"`
	Seed             *int     `toml:"seed" json:"seed,omitempty"`
	Stop             []string `toml:"stop" json:"stop,omitempty"`
	// NumKeep (n_keep on llama-server) and NumGPU (Ollama only), as the
	// plugin's sampler offers them (D164).
	NumKeep *int `toml:"num_keep" json:"num_keep,omitempty"`
	NumGPU  *int `toml:"num_gpu" json:"num_gpu,omitempty"`
}

// Agent holds the agent settings that are not guards.
type Agent struct {
	Mode    string `toml:"mode" json:"mode"`         // act or plan
	HostIDE string `toml:"host_ide" json:"host_ide"` // the IDE named in the system prompt
	// MaxIterations caps the agent's turns; 0 means no cap.
	MaxIterations *int `toml:"max_iterations" json:"max_iterations"`
	// MistakeLimit is the number of consecutive mistakes that stops the run.
	MistakeLimit *int `toml:"mistake_limit" json:"mistake_limit"`
	// ToolResultCap is the most characters of a tool result kept.
	ToolResultCap *int `toml:"tool_result_cap" json:"tool_result_cap"`
	// Approval is the approval policy; only "auto" exists so far.
	Approval     string       `toml:"approval" json:"approval"`
	Checkpoints  *bool        `toml:"checkpoints" json:"checkpoints"`
	TaskProgress TaskProgress `toml:"task_progress" json:"task_progress"`
	SubAgents    SubAgents    `toml:"sub_agents" json:"sub_agents"`
	// ConfigExtensions lists what the agent may load from the workspace:
	// rules, skills, workflows, plugins, hooks. Stated, even when empty.
	ConfigExtensions *[]string `toml:"config_extensions" json:"config_extensions"`
	// BundledSkills lists the SDK's bundled skills that are on. Stated,
	// even when empty.
	BundledSkills *[]string `toml:"bundled_skills" json:"bundled_skills"`
	// DisabledTools removes tools from the list the model is offered.
	DisabledTools []string `toml:"disabled_tools" json:"disabled_tools,omitempty"`
	// Escalation to an expert model. Must be stated; only false is
	// supported so far.
	Escalation *bool `toml:"escalation" json:"escalation"`
	// LSP gives the agent the editor's language servers, as the VS Code
	// extension does (040 §6.1, D149). Left out, or off, the run has what
	// every run before it had, and the arm keeps its identity.
	LSP *LSP `toml:"lsp" json:"lsp,omitempty"`
	// Browser gives the agent the extension's browser, render_image and
	// transform_image on the lane's Chrome (040 §6.1.3, D150). Left out, or
	// off, the arm keeps its identity.
	Browser *Browser `toml:"browser" json:"browser,omitempty"`
	// PromptTemplate chooses the session's prompt template (040 §6.1.4,
	// D155). Left out, it is "auto": the extension's choice, with the
	// model's family asked of an Ollama or xOllama server.
	PromptTemplate *PromptTemplate `toml:"prompt_template" json:"prompt_template,omitempty"`
	// ToolResultFormat is the plugin's "Tool Results": "text" or "json".
	// Left out, the SDK's own (D164).
	ToolResultFormat string `toml:"tool_result_format" json:"tool_result_format,omitempty"`
	// ReadLimit is the plugin's "Read size limit (characters)": a file read
	// longer than this is refused; 0 is the switch "Refuse oversized reads"
	// off. Left out, the SDK's own (24,000) (D164).
	ReadLimit *int `toml:"read_limit" json:"read_limit,omitempty"`
	// Language is the plugin's "Preferred Language": anything but English
	// adds "# Preferred Language / Speak in <language>." to the system
	// prompt, as the extension does (D164).
	Language string `toml:"language" json:"language,omitempty"`
	// Notices are the plugin's generation notices on opencoti and xOllama:
	// texts the server puts into the reasoning or the answer at the steps
	// given (D164).
	Notices *Notices `toml:"notices" json:"notices,omitempty"`
}

// Notices is the provider configuration's notices (opencoti, xOllama).
type Notices struct {
	Enabled         *bool    `toml:"enabled" json:"enabled,omitempty"`
	ThinkSteps      []int    `toml:"think_steps" json:"think_steps,omitempty"`
	AnswerSteps     []int    `toml:"answer_steps" json:"answer_steps,omitempty"`
	ThinkTemplates  []string `toml:"think_templates" json:"think_templates,omitempty"`
	AnswerTemplates []string `toml:"answer_templates" json:"answer_templates,omitempty"`
}

// PromptTemplate is the system prompt and tool descriptions a session is
// given (D155). Use is "auto" (the template the extension would choose:
// the model's family from the server's /api/show, then its name and
// provider, merged over default.md), "default" (default.md alone, whatever
// the model), "custom" (the file File, merged over default.md) or the name
// of a template the SDK build or the workspace has (such as "qwen"),
// merged over default.md whatever the model.
type PromptTemplate struct {
	Use string `toml:"use" json:"use,omitempty"`
	// File is a custom template, relative to the configuration directory
	// (the arms directory's parent). Only its content is the arm's.
	File string `toml:"file" json:"-"`
	// FileName is File's base name: the template's name when its
	// frontmatter gives none. Shown, not identity.
	FileName string `toml:"-" json:"file_name,omitempty"`
	// Text and SHA256 are the custom file's content, read when the arm is
	// loaded: the runner is given the text, and both are the arm's identity.
	Text   string `toml:"-" json:"text,omitempty"`
	SHA256 string `toml:"-" json:"sha256,omitempty"`
	// Disabled are templates "auto" leaves out, by name, as the
	// extension's On checkbox per template does (SDK 4.100.288,
	// disabledPromptTemplates; D157): the models one claimed fall to the
	// next claim and in the end to default.md, which cannot be left out.
	// Only with "auto"; lower-cased, sorted and without repeats in the
	// resolved arm, and absent when empty, so an arm without it keeps its
	// identity.
	Disabled []string `toml:"disabled" json:"disabled,omitempty"`
}

// disabledTemplates is t.Disabled as the SDK reads it: trimmed,
// lower-cased, without repeats, sorted.
func disabledTemplates(t *PromptTemplate) []string {
	if t == nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, n := range t.Disabled {
		n = strings.ToLower(strings.TrimSpace(n))
		if n != "" && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// maxTemplateBytes caps a custom template file.
const maxTemplateBytes = 256 << 10

var templateNameRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// ollamaNative are the providers whose server the SDK asks for a model's
// family (@cerebriline/shared isOllamaNativeProvider).
func ollamaNative(provider string) bool { return provider == "ollama" || provider == "xollama" }

// readTemplate reads a custom template's file into the arm, relative to
// the configuration directory, the parent of the arms directory dir.
func (a *Arm) readTemplate(dir string) error {
	t := a.Agent.PromptTemplate
	if t == nil || t.Use != "custom" || t.File == "" {
		return nil
	}
	path := t.File
	if !filepath.IsAbs(path) {
		path = filepath.Join(filepath.Dir(dir), path)
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("agent.prompt_template.file: %w", err)
	}
	if len(b) > maxTemplateBytes {
		return fmt.Errorf("agent.prompt_template.file %s: %d bytes, more than %d", t.File, len(b), maxTemplateBytes)
	}
	sum := sha256.Sum256(b)
	c := *t
	c.FileName, c.Text, c.SHA256 = filepath.Base(path), string(b), hex.EncodeToString(sum[:])
	a.Agent.PromptTemplate = &c
	return nil
}

// Browser is the extension's Chrome surface (D150).
type Browser struct {
	Enabled *bool `toml:"enabled" json:"enabled,omitempty"`
}

// LSP is the editor's language-server surface: ask_lsp, the extension's
// check_file reading the servers' diagnostics, and the diagnostics an edit
// introduced appended to its result (D149). The servers are the lane
// image's, under the runner's prefix (images/lsp and the layers).
type LSP struct {
	Enabled *bool `toml:"enabled" json:"enabled,omitempty"`
	// DiagnosticsAfterEdits is on unless stated off: the extension always
	// reports them. Off, the tools stay and the edits report nothing.
	DiagnosticsAfterEdits *bool `toml:"diagnostics_after_edits" json:"diagnostics_after_edits,omitempty"`
}

// TaskProgress is the focus chain.
type TaskProgress struct {
	Enabled  *bool `toml:"enabled" json:"enabled"`
	Interval *int  `toml:"interval" json:"interval,omitempty"`
}

// SubAgents says whether the agent may delegate.
type SubAgents struct {
	Spawn *bool `toml:"spawn" json:"spawn"`
	Teams *bool `toml:"teams" json:"teams"`
}

// Guards are the interventions that change what a model's run looks like.
// Every one is stated (spec 030 section 5.1): there is no default.
type Guards struct {
	LoopDetection       LoopDetection `toml:"loop_detection" json:"loop_detection"`
	ReasoningLoop       ReasoningLoop `toml:"reasoning_loop" json:"reasoning_loop"`
	ReasoningRepetition Switch        `toml:"reasoning_repetition" json:"reasoning_repetition"`
	StrongNudges        Switch        `toml:"strong_nudges" json:"strong_nudges"`
	ToolIntent          Switch        `toml:"tool_intent" json:"tool_intent"`
	StaleReadRewrites   Switch        `toml:"stale_read_rewrites" json:"stale_read_rewrites"`
	// EditVerification is off, nudge or require.
	EditVerification string `toml:"edit_verification" json:"edit_verification"`
	// StopOn lists the guard trips that end the run, as a failed run (D99,
	// D100): a guard ("loop_detection") or a guard and a phase
	// ("nudge.non_convergence"). Stated in every arm; an empty list stops
	// nothing and is left out of the resolved arm, so the arms from before
	// it keep their identity.
	StopOn *[]string `toml:"stop_on" json:"stop_on,omitempty"`
}

// HarnessGuards are the guards of the harness itself that guards.stop_on
// may name: they observe unless an arm names them, and then the daemon
// stops the run at their first trip (D135).
var HarnessGuards = map[string]bool{"repetition_guard": true}

// guardPhases are the guards that announce their actions and the phases
// they announce, as SDK 4.100.259 sends them (Cerebriline's table of
// 2026-10-23); runner/guards.mjs counts the same kinds. A nudge's phase is
// which nudge it was.
var guardPhases = map[string][]string{
	"loop_detection":      {"soft", "hard", "stopped"},
	"reasoning_loop":      {"cut", "aborted", "removed"},
	"tool_intent_overrun": {"cut"},
	"nudge":               {"no_tool_call", "unparsed_tool_call", "announced_intent", "non_convergence", "silent_repetition"},
	"edit_verification":   {"nudge"},
	"checklist_close_out": {"nudge"},
	"team_obligation":     {"nudge"},
	"struggle":            {"nudge", "offer"},
}

// Switch is a guard that is on, with the SDK's own parameters, or off.
type Switch struct {
	Enabled *bool `toml:"enabled" json:"enabled"`
}

// ReasoningLoop is the SDK's reasoning-loop guard. It cuts a turn whose
// reasoning has collapsed; after MaxConsecutiveTrips turns cut one after
// another the SDK asks the host whether the run ends, and the runner answers
// from stop_on alone (D108): the run ends only if stop_on names
// reasoning_loop or reasoning_loop.aborted.
type ReasoningLoop struct {
	Enabled             *bool `toml:"enabled" json:"enabled"`
	MaxConsecutiveTrips *int  `toml:"max_consecutive_trips" json:"max_consecutive_trips,omitempty"`
}

// sdkReasoningLoopTrips is the SDK's own maxConsecutiveTrips (gt in
// @cerebriline/agents, 4.100.250 to 4.100.262): stated, it is left out of
// the resolved arm, so the arms from before the field keep their identity.
const sdkReasoningLoopTrips = 3

// LoopDetection is the repeated-tool-call guard.
type LoopDetection struct {
	Enabled *bool `toml:"enabled" json:"enabled"`
	Soft    *int  `toml:"soft" json:"soft,omitempty"`
	Hard    *int  `toml:"hard" json:"hard,omitempty"`
}

// Compaction is the context compaction. Stated like a guard: a compaction
// that hides a loop makes a different arm.
type Compaction struct {
	Enabled            *bool  `toml:"enabled" json:"enabled"`
	Strategy           string `toml:"strategy" json:"strategy,omitempty"` // basic or agentic
	KeepRecentMessages *bool  `toml:"keep_recent_messages" json:"keep_recent_messages,omitempty"`
	Council            *bool  `toml:"council" json:"council,omitempty"`
	ThinkingSummary    *bool  `toml:"thinking_summary" json:"thinking_summary,omitempty"`
	CappedThinking     *bool  `toml:"capped_thinking" json:"capped_thinking,omitempty"`
	// ForceFullFrom forces a full compaction from the nth one on; 0 is off.
	ForceFullFrom *int `toml:"force_full_from" json:"force_full_from,omitempty"`
	// The plugin's compaction prompts (Features): empty is the built-in.
	// A prompt template's "# compaction: <id>" section comes first, as in
	// the extension (D164).
	SummaryPrompt            string `toml:"summary_prompt" json:"summary_prompt,omitempty"`
	FullSummaryPrompt        string `toml:"full_summary_prompt" json:"full_summary_prompt,omitempty"`
	ThinkingSummaryPrompt    string `toml:"thinking_summary_prompt" json:"thinking_summary_prompt,omitempty"`
	CouncilWriterPrompt      string `toml:"council_writer_prompt" json:"council_writer_prompt,omitempty"`
	CouncilCriticPrompt      string `toml:"council_critic_prompt" json:"council_critic_prompt,omitempty"`
	CouncilSynthesizerPrompt string `toml:"council_synthesizer_prompt" json:"council_synthesizer_prompt,omitempty"`
	CappedThinkingPrompt     string `toml:"capped_thinking_prompt" json:"capped_thinking_prompt,omitempty"`
}

// Protocol is the change protocol.
type Protocol struct {
	Mode            string `toml:"mode" json:"mode"` // off or static
	MaxChanges      *int   `toml:"max_changes" json:"max_changes,omitempty"`
	MaxTransactions *int   `toml:"max_transactions" json:"max_transactions,omitempty"`
}

// ArmLimits are the arm's limits, in seconds. A task's own limit, when
// lower, wins; the run record says which fired and who owned it.
type ArmLimits struct {
	WallS *int `toml:"wall_s" json:"wall_s"`
	// IdleS is how long the event stream may be silent; 0 means no limit.
	IdleS *int `toml:"idle_s" json:"idle_s"`
}

// Harness pins what runs the agent.
// Accepts names what would make a run INVALID and is, for this arm, the
// thing under test (D73). Left out, nothing is accepted; an arm that leaves
// the section out keeps the identity it had before the section existed.
type Accepts struct {
	// ModelReload: the server loading the model again in the middle of a run.
	ModelReload bool `toml:"model_reload" json:"model_reload,omitempty"`
	// PartialGPU: a model that sits only partly on the GPU.
	PartialGPU bool `toml:"partial_gpu" json:"partial_gpu,omitempty"`
}

type Harness struct {
	// SDKRelease is the SDK's release version. A run whose installed SDK
	// is another release does not start (decision D54).
	SDKRelease string `toml:"sdk_release" json:"sdk_release"`
}

var (
	armNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]*$`)
	// A release number, or one followed by "+" and a commit for a build
	// that was never released.
	releaseRE = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(\+[0-9A-Za-z][0-9A-Za-z.-]*)?$`)
	histories = map[string]bool{"auto": true, "all": true, "last": true, "none": true}
	// languages are the plugin's Preferred Language keys (its
	// shared/Languages.ts); the extension writes the key itself into the
	// system prompt.
	languages = map[string]bool{"en": true, "ar": true, "pt-BR": true, "cs": true, "fr": true, "de": true, "hi": true, "hu": true, "it": true,
		"ja": true, "ko": true, "pl": true, "pt-PT": true, "ru": true, "zh-CN": true, "es": true, "zh-TW": true, "tr": true}
	efforts   = map[string]bool{"minimal": true, "low": true, "medium": true, "high": true, "xhigh": true, "max": true}
	extKinds  = map[string]bool{"rules": true, "skills": true, "workflows": true, "plugins": true, "hooks": true}
)

// LoadArm loads the arm called name from dir, resolving what it extends.
func LoadArm(dir, name string) (*Arm, error) {
	merged, origins, err := loadArmTree(dir, name, nil)
	if err != nil {
		return nil, err
	}
	delete(merged, "extends")
	delete(origins, "extends")
	var buf bytes.Buffer
	if err := toml.NewEncoder(&buf).Encode(merged); err != nil {
		return nil, fmt.Errorf("arm %s: %w", name, err)
	}
	var a Arm
	md, err := toml.Decode(buf.String(), &a)
	if err != nil {
		return nil, fmt.Errorf("arm %s: %w", name, err)
	}
	if u := md.Undecoded(); len(u) > 0 {
		keys := make([]string, len(u))
		for i, k := range u {
			keys[i] = fmt.Sprintf("%s (from %s)", k, origins[k.String()])
		}
		return nil, fmt.Errorf("arm %s: unknown fields: %s", name, strings.Join(keys, ", "))
	}
	a.Name, a.Origins = name, origins
	a.dropInherited(armChain(dir, name))
	delete(a.Origins, "template")
	if a.Template {
		// A template is checked when something extends it.
		return &a, nil
	}
	problems := a.Validate()
	if err := a.readTemplate(dir); err != nil {
		problems = append(problems, err.Error())
	}
	if len(problems) > 0 {
		return nil, &ArmError{Arm: name, Problems: problems}
	}
	a.ID = a.hash()
	return &a, nil
}

// LoadArms loads every arm in dir, by name, templates left out.
func LoadArms(dir string) (map[string]*Arm, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*.toml"))
	if err != nil {
		return nil, err
	}
	out := map[string]*Arm{}
	for _, p := range paths {
		name := strings.TrimSuffix(filepath.Base(p), ".toml")
		a, err := LoadArm(dir, name)
		if err != nil {
			return nil, err
		}
		if a.Template {
			continue
		}
		out[name] = a
	}
	return out, nil
}

// ArmParent is the arm an arm's file extends, or "" for none.
func ArmParent(dir, name string) string {
	if chain := armChain(dir, name); len(chain) > 1 {
		return chain[1]
	}
	return ""
}

// armChain lists an arm and its parents, the arm first. It is called after
// loadArmTree succeeded, so every file exists and there is no cycle.
func armChain(dir, name string) []string {
	var chain []string
	for name != "" {
		chain = append(chain, name)
		var m struct {
			Extends string `toml:"extends"`
		}
		toml.DecodeFile(filepath.Join(dir, name+".toml"), &m)
		name = m.Extends
	}
	return chain
}

// dropInherited clears the settings of a feature that a child switched off
// when those settings come from a parent further up. A child cannot unset a
// parent's value, so without this an arm could never switch off a guard its
// parent configures. A setting stated in the same file as the switch, or
// below it, is not cleared: Validate reports it, because there it is a
// mistake.
func (a *Arm) dropInherited(chain []string) {
	rank := func(key string) int {
		for i, f := range chain {
			if f == a.Origins[key] {
				return i
			}
		}
		return -1
	}
	// inherited reports whether key was stated further up than the switch.
	inherited := func(sw, key string) bool { return rank(key) > rank(sw) && rank(sw) >= 0 }
	drop := func(sw, key string, clear func()) {
		if inherited(sw, key) {
			clear()
			delete(a.Origins, key)
		}
	}
	if a.Guards.LoopDetection.Enabled != nil && !*a.Guards.LoopDetection.Enabled {
		drop("guards.loop_detection.enabled", "guards.loop_detection.soft", func() { a.Guards.LoopDetection.Soft = nil })
		drop("guards.loop_detection.enabled", "guards.loop_detection.hard", func() { a.Guards.LoopDetection.Hard = nil })
	}
	if c := &a.Compaction; c.Enabled != nil && !*c.Enabled {
		const sw = "compaction.enabled"
		drop(sw, "compaction.strategy", func() { c.Strategy = "" })
		drop(sw, "compaction.keep_recent_messages", func() { c.KeepRecentMessages = nil })
		drop(sw, "compaction.council", func() { c.Council = nil })
		drop(sw, "compaction.thinking_summary", func() { c.ThinkingSummary = nil })
		drop(sw, "compaction.capped_thinking", func() { c.CappedThinking = nil })
		drop(sw, "compaction.force_full_from", func() { c.ForceFullFrom = nil })
	}
	if a.Protocol.Mode == "off" {
		drop("protocol.mode", "protocol.max_changes", func() { a.Protocol.MaxChanges = nil })
		drop("protocol.mode", "protocol.max_transactions", func() { a.Protocol.MaxTransactions = nil })
	}
	if tp := &a.Agent.TaskProgress; tp.Enabled != nil && !*tp.Enabled {
		drop("agent.task_progress.enabled", "agent.task_progress.interval", func() { tp.Interval = nil })
	}
	if th := &a.Thinking; th.Owner == "tag" || (th.Enabled != nil && !*th.Enabled) {
		sw := "thinking.owner"
		if th.Owner != "tag" {
			sw = "thinking.enabled"
		}
		drop(sw, "thinking.effort", func() { th.Effort = "" })
		drop(sw, "thinking.budget_tokens", func() { th.BudgetTokens = nil })
		drop(sw, "thinking.budget_message", func() { th.BudgetMessage = "" })
		drop(sw, "thinking.level", func() { th.Level = "" })
		if th.Owner == "tag" {
			drop(sw, "thinking.enabled", func() { th.Enabled = nil })
		}
	}
	if sm := &a.Sampler; sm.Owner == "tag" {
		const sw = "sampler.owner"
		drop(sw, "sampler.name", func() { sm.Name = "" })
		drop(sw, "sampler.temperature", func() { sm.Temperature = nil })
		drop(sw, "sampler.top_p", func() { sm.TopP = nil })
		drop(sw, "sampler.top_k", func() { sm.TopK = nil })
		drop(sw, "sampler.min_p", func() { sm.MinP = nil })
		drop(sw, "sampler.typical_p", func() { sm.TypicalP = nil })
		drop(sw, "sampler.repeat_penalty", func() { sm.RepeatPenalty = nil })
		drop(sw, "sampler.repeat_last_n", func() { sm.RepeatLastN = nil })
		drop(sw, "sampler.presence_penalty", func() { sm.PresencePenalty = nil })
		drop(sw, "sampler.frequency_penalty", func() { sm.FrequencyPenalty = nil })
		drop(sw, "sampler.seed", func() { sm.Seed = nil })
		drop(sw, "sampler.stop", func() { sm.Stop = nil })
		drop(sw, "sampler.num_keep", func() { sm.NumKeep = nil })
		drop(sw, "sampler.num_gpu", func() { sm.NumGPU = nil })
	}
}

// ArmError lists everything wrong with an arm.
type ArmError struct {
	Arm      string
	Problems []string
}

func (e *ArmError) Error() string {
	return fmt.Sprintf("arm %s is not valid:\n  - %s", e.Arm, strings.Join(e.Problems, "\n  - "))
}

// loadArmTree reads an arm file and its parents into one map, child over
// parent, and records which file each leaf value came from.
//
// A switch in a child also switches off what hangs under it in a parent: see
// dropInherited.
func loadArmTree(dir, name string, seen []string) (map[string]any, map[string]string, error) {
	if !armNameRE.MatchString(name) {
		return nil, nil, fmt.Errorf("arm: %q is not a valid arm name", name)
	}
	for _, s := range seen {
		if s == name {
			return nil, nil, fmt.Errorf("arm: %s extends itself through %s", name, strings.Join(seen, " -> "))
		}
	}
	path := filepath.Join(dir, name+".toml")
	var m map[string]any
	if _, err := toml.DecodeFile(path, &m); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, fmt.Errorf("arm: no arm %q in %s", name, dir)
		}
		return nil, nil, fmt.Errorf("arm: %w", err)
	}
	origins := map[string]string{}
	markOrigins(m, "", name, origins)
	parent, _ := m["extends"].(string)
	if _, has := m["extends"]; has && parent == "" {
		return nil, nil, fmt.Errorf("arm %s: extends must name an arm", name)
	}
	if parent == "" {
		return m, origins, nil
	}
	pm, po, err := loadArmTree(dir, parent, append(seen, name))
	if err != nil {
		return nil, nil, err
	}
	delete(pm, "template")
	delete(po, "template")
	mergeMaps(pm, m)
	for k, v := range origins {
		// A child that restates an array or scalar replaces the parent's;
		// origins of the parent's leaves under it no longer apply.
		for pk := range po {
			if strings.HasPrefix(pk, k+".") {
				delete(po, pk)
			}
		}
		po[k] = v
	}
	return pm, po, nil
}

func markOrigins(m map[string]any, prefix, file string, out map[string]string) {
	for k, v := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok {
			markOrigins(sub, key, file, out)
			continue
		}
		out[key] = file
	}
}

// mergeMaps lays src over dst. Tables merge; anything else is replaced.
func mergeMaps(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				mergeMaps(dm, sm)
				continue
			}
		}
		dst[k] = v
	}
}

// Validate returns everything that is wrong or unstated in a resolved arm.
func (a *Arm) Validate() []string {
	var p []string
	bad := func(format string, args ...any) { p = append(p, fmt.Sprintf(format, args...)) }
	need := func(ok bool, field string) {
		if !ok {
			bad("%s is not stated", field)
		}
	}
	need(a.Endpoint != "", "endpoint")
	for _, r := range a.Requires {
		if k, _, ok := strings.Cut(r, "="); !ok || strings.TrimSpace(k) == "" {
			bad("requires %q: a lane label is key=value", r)
		}
	}
	need(a.Model.Provider != "", "model.provider")
	need(a.Model.Model != "", "model.model")
	need(a.Model.ContextWindow != nil, "model.context_window")
	need(a.Model.OutputTokens != nil, "model.output_tokens (0 leaves it to the SDK's rule)")
	if a.Model.ContextWindow != nil && *a.Model.ContextWindow <= 0 {
		bad("model.context_window must be positive")
	}
	if a.Model.OutputTokens != nil && *a.Model.OutputTokens < 0 {
		bad("model.output_tokens must not be negative")
	}

	switch a.Thinking.Owner {
	case "tag":
		if a.Thinking.Enabled != nil || a.Thinking.Effort != "" || a.Thinking.BudgetTokens != nil || a.Thinking.BudgetMessage != "" || a.Thinking.Level != "" {
			bad("thinking.owner is \"tag\": the arm must not state thinking values, since none is sent")
		}
	case "arm":
		need(a.Thinking.Enabled != nil, "thinking.enabled")
		if a.Thinking.Effort != "" && !efforts[a.Thinking.Effort] {
			bad("thinking.effort %q is not one of minimal, low, medium, high, xhigh, max", a.Thinking.Effort)
		}
		if a.Thinking.Enabled != nil && !*a.Thinking.Enabled && (a.Thinking.Effort != "" || a.Thinking.BudgetTokens != nil || a.Thinking.BudgetMessage != "" || a.Thinking.Level != "") {
			bad("thinking is off: effort, budget_tokens, budget_message and level must not be stated")
		}
		if l := a.Thinking.Level; l != "" && strings.TrimSpace(l) != l {
			bad("thinking.level %q has blanks around it", l)
		}
		if m := a.Thinking.BudgetMessage; m != "" && strings.TrimSpace(m) == "" {
			bad("thinking.budget_message is only blanks: leave it out to send none")
		}
	default:
		bad("thinking.owner must be \"tag\" or \"arm\"")
	}
	// The plugin's settings that were not arm settings before D164.
	if t := a.Model.RequestTimeoutS; t != nil {
		if *t <= 0 {
			bad("model.request_timeout_s must be positive")
		} else if !ollamaNative(a.Model.Provider) {
			bad("model.request_timeout_s: the SDK applies a request timeout on ollama and xollama only, not on %s", a.Model.Provider)
		}
	}
	if s := a.Sampler.NumGPU; s != nil && !ollamaNative(a.Model.Provider) {
		bad("sampler.num_gpu is an Ollama option: %s does not take it", a.Model.Provider)
	}
	if f := a.Agent.ToolResultFormat; f != "" && f != "text" && f != "json" {
		bad("agent.tool_result_format %q is not text or json", f)
	}
	if r := a.Agent.ReadLimit; r != nil && *r < 0 {
		bad("agent.read_limit must not be negative (0 switches the refusal of oversized reads off)")
	}
	if l := a.Agent.Language; l != "" && !languages[l] {
		bad("agent.language %q is not one of the plugin's: %s", l, strings.Join(sortedTrue(languages), ", "))
	}
	if n := a.Agent.Notices; n != nil {
		if p := a.Model.Provider; p != "opencoti" && p != "xollama" {
			bad("agent.notices: generation notices are an opencoti and xOllama setting, not %s", p)
		}
		for name, steps := range map[string][]int{"think_steps": n.ThinkSteps, "answer_steps": n.AnswerSteps} {
			if len(steps) > 4 {
				bad("agent.notices.%s: at most 4 steps", name)
			}
			for _, v := range steps {
				if v < 1 || v > 99 {
					bad("agent.notices.%s: a step is from 1 to 99, not %d", name, v)
				}
			}
		}
		if len(n.ThinkTemplates) > 4 || len(n.AnswerTemplates) > 4 {
			bad("agent.notices: at most 4 templates of each kind")
		}
	}
	need(a.Thinking.ReasoningHistory != "", "thinking.reasoning_history")
	need(a.Thinking.ReasoningInline != nil, "thinking.reasoning_inline")
	if h := a.Thinking.ReasoningHistory; h != "" && !histories[h] {
		bad("thinking.reasoning_history %q is not one of auto, all, last, none", h)
	}

	s := &a.Sampler
	values := s.Temperature != nil || s.TopP != nil || s.TopK != nil || s.MinP != nil || s.TypicalP != nil ||
		s.RepeatPenalty != nil || s.RepeatLastN != nil || s.PresencePenalty != nil || s.FrequencyPenalty != nil ||
		s.Seed != nil || len(s.Stop) > 0 || s.NumKeep != nil || s.NumGPU != nil
	switch s.Owner {
	case "tag":
		if values || s.Name != "" {
			bad("sampler.owner is \"tag\": the arm must not state a sampler, since none is sent")
		}
	case "arm":
		need(s.Name != "", "sampler.name")
		if !values {
			bad("sampler.owner is \"arm\" and no sampler value is stated")
		}
	default:
		bad("sampler.owner must be \"tag\" or \"arm\"")
	}

	g := &a.Agent
	if g.Mode != "act" && g.Mode != "plan" {
		bad("agent.mode must be \"act\" or \"plan\"")
	}
	need(g.HostIDE != "", "agent.host_ide")
	need(g.MaxIterations != nil, "agent.max_iterations (0 means no cap)")
	need(g.MistakeLimit != nil, "agent.mistake_limit")
	need(g.ToolResultCap != nil, "agent.tool_result_cap")
	if g.MistakeLimit != nil && *g.MistakeLimit < 1 {
		bad("agent.mistake_limit must be 1 or more; the SDK has no way to switch it off")
	}
	if g.ToolResultCap != nil && *g.ToolResultCap < 1 {
		bad("agent.tool_result_cap must be positive")
	}
	if g.MaxIterations != nil && *g.MaxIterations < 0 {
		bad("agent.max_iterations must not be negative")
	}
	if g.Approval != "auto" {
		bad("agent.approval must be \"auto\"; no other policy is supported yet")
	}
	need(g.Checkpoints != nil, "agent.checkpoints")
	need(g.TaskProgress.Enabled != nil, "agent.task_progress.enabled")
	if on(g.TaskProgress.Enabled) {
		need(g.TaskProgress.Interval != nil, "agent.task_progress.interval")
	} else if g.TaskProgress.Interval != nil {
		bad("agent.task_progress is off: interval must not be stated")
	}
	need(g.SubAgents.Spawn != nil, "agent.sub_agents.spawn")
	need(g.SubAgents.Teams != nil, "agent.sub_agents.teams")
	need(g.ConfigExtensions != nil, "agent.config_extensions (an empty list loads nothing from the workspace)")
	if g.ConfigExtensions != nil {
		for _, k := range *g.ConfigExtensions {
			if !extKinds[k] {
				bad("agent.config_extensions: %q is not one of rules, skills, workflows, plugins, hooks", k)
			}
		}
	}
	need(g.BundledSkills != nil, "agent.bundled_skills (an empty list switches all of them off)")
	need(g.Escalation != nil, "agent.escalation")
	if on(g.Escalation) {
		bad("agent.escalation: an expert model is not supported yet")
	}

	gd := &a.Guards
	need(gd.LoopDetection.Enabled != nil, "guards.loop_detection.enabled")
	if on(gd.LoopDetection.Enabled) {
		need(gd.LoopDetection.Soft != nil && gd.LoopDetection.Hard != nil, "guards.loop_detection.soft and .hard")
	} else if gd.LoopDetection.Soft != nil || gd.LoopDetection.Hard != nil {
		bad("guards.loop_detection is off: soft and hard must not be stated")
	}
	need(gd.ReasoningLoop.Enabled != nil, "guards.reasoning_loop.enabled")
	if on(gd.ReasoningLoop.Enabled) {
		need(gd.ReasoningLoop.MaxConsecutiveTrips != nil, "guards.reasoning_loop.max_consecutive_trips")
		if n := gd.ReasoningLoop.MaxConsecutiveTrips; n != nil && *n < 1 {
			bad("guards.reasoning_loop.max_consecutive_trips must be 1 or more")
		}
	} else if gd.ReasoningLoop.MaxConsecutiveTrips != nil {
		bad("guards.reasoning_loop is off: max_consecutive_trips must not be stated")
	}
	need(gd.ReasoningRepetition.Enabled != nil, "guards.reasoning_repetition.enabled")
	need(gd.StrongNudges.Enabled != nil, "guards.strong_nudges.enabled")
	need(gd.ToolIntent.Enabled != nil, "guards.tool_intent.enabled")
	need(gd.StaleReadRewrites.Enabled != nil, "guards.stale_read_rewrites.enabled")
	need(gd.StopOn != nil, "guards.stop_on")
	if gd.StopOn != nil {
		for _, sel := range *gd.StopOn {
			guard, phase, hasPhase := strings.Cut(sel, ".")
			phases, known := guardPhases[guard]
			switch {
			case HarnessGuards[guard] && !hasPhase:
				// A guard of the harness, stopped by the daemon (D135).
			case HarnessGuards[guard]:
				bad("guards.stop_on: %q: %s has no phases", sel, guard)
			case !known:
				bad("guards.stop_on: %q names no guard that announces its actions", sel)
			case hasPhase && !slices.Contains(phases, phase):
				bad("guards.stop_on: %q: %s announces %s", sel, guard, strings.Join(phases, ", "))
			}
		}
	}
	switch gd.EditVerification {
	case "off", "nudge", "require":
	case "":
		bad("guards.edit_verification is not stated")
	default:
		bad("guards.edit_verification must be off, nudge or require")
	}

	c := &a.Compaction
	need(c.Enabled != nil, "compaction.enabled")
	if on(c.Enabled) {
		if c.Strategy != "basic" && c.Strategy != "agentic" {
			bad("compaction.strategy must be \"basic\" or \"agentic\"")
		}
		need(c.KeepRecentMessages != nil, "compaction.keep_recent_messages")
		need(c.Council != nil, "compaction.council")
		need(c.ThinkingSummary != nil, "compaction.thinking_summary")
		need(c.CappedThinking != nil, "compaction.capped_thinking")
		need(c.ForceFullFrom != nil, "compaction.force_full_from (0 is off)")
	} else if c.Enabled != nil && (c.Strategy != "" || c.KeepRecentMessages != nil || c.Council != nil ||
		c.ThinkingSummary != nil || c.CappedThinking != nil || c.ForceFullFrom != nil) {
		bad("compaction is off: its other settings must not be stated")
	}

	switch a.Protocol.Mode {
	case "off":
		if a.Protocol.MaxChanges != nil || a.Protocol.MaxTransactions != nil {
			bad("protocol.mode is off: max_changes and max_transactions must not be stated")
		}
	case "static":
		need(a.Protocol.MaxChanges != nil, "protocol.max_changes")
		need(a.Protocol.MaxTransactions != nil, "protocol.max_transactions")
	case "":
		bad("protocol.mode is not stated")
	default:
		bad("protocol.mode must be \"off\" or \"static\"")
	}

	need(a.Limits.WallS != nil, "limits.wall_s")
	need(a.Limits.IdleS != nil, "limits.idle_s (0 means no limit)")
	if a.Limits.WallS != nil && *a.Limits.WallS <= 0 {
		bad("limits.wall_s must be positive")
	}
	if a.Limits.IdleS != nil && *a.Limits.IdleS < 0 {
		bad("limits.idle_s must not be negative")
	}
	if t := a.Agent.PromptTemplate; t != nil {
		switch {
		case t.Use == "custom":
			need(t.File != "", "agent.prompt_template.file (use is \"custom\")")
		case t.File != "":
			bad("agent.prompt_template.file is stated: use must be \"custom\"")
		}
		if t.Use != "" && !templateNameRE.MatchString(t.Use) {
			bad("agent.prompt_template.use %q: \"auto\", \"default\", \"custom\" or a template's name", t.Use)
		}
		if len(t.Disabled) > 0 && t.Use != "" && t.Use != "auto" {
			bad("agent.prompt_template.disabled is stated: use must be \"auto\" (it leaves templates out of the extension's choice)")
		}
		for _, n := range t.Disabled {
			switch n = strings.TrimSpace(n); {
			case !templateNameRE.MatchString(n):
				bad("agent.prompt_template.disabled %q: a template's name", n)
			case strings.EqualFold(n, "default"):
				bad("agent.prompt_template.disabled names default: it cannot be left out, every other template is layered on it")
			}
		}
	}
	if !releaseRE.MatchString(a.Harness.SDKRelease) {
		bad("harness.sdk_release must name an SDK build: a release such as 4.100.250, or 4.100.250+<commit> for one that was never released")
	}
	return p
}

func on(b *bool) bool { return b != nil && *b }

// Resolved returns the arm as canonical JSON: what a run stores and what the
// runner is given. Keys are in a fixed order.
func (a *Arm) Resolved() []byte {
	if s := a.Guards.StopOn; s != nil && len(*s) == 0 {
		c := *a
		c.Guards.StopOn = nil
		a = &c
	}
	// 3 is the SDK's own limit of turns cut for a reasoning loop (D108).
	if n := a.Guards.ReasoningLoop.MaxConsecutiveTrips; n != nil && *n == sdkReasoningLoopTrips {
		c := *a
		c.Guards.ReasoningLoop.MaxConsecutiveTrips = nil
		a = &c
	}
	// "auto" with inlining is what the SDK does when it is told nothing.
	if th := a.Thinking; th.ReasoningHistory == "auto" && th.ReasoningInline != nil && *th.ReasoningInline {
		c := *a
		c.Thinking.ReasoningHistory, c.Thinking.ReasoningInline = "", nil
		a = &c
	}
	// The language servers off is what every arm had before them (D149);
	// their diagnostics after edits on is what the extension does.
	if l := a.Agent.LSP; l != nil {
		c := *a
		if l.Enabled == nil || !*l.Enabled {
			c.Agent.LSP = nil
		} else if l.DiagnosticsAfterEdits != nil && *l.DiagnosticsAfterEdits {
			c.Agent.LSP = &LSP{Enabled: l.Enabled}
		}
		a = &c
	}
	if br := a.Agent.Browser; br != nil && (br.Enabled == nil || !*br.Enabled) {
		c := *a
		c.Agent.Browser = nil
		a = &c
	}
	// The prompt template (D155). "auto" asks an Ollama or xOllama server
	// for the model's family, which no run before it did, so an arm on
	// either provider names it and changes identity; on any other provider
	// the SDK asks nothing, the session is what it was, and so is the arm.
	// Templates left out (D157) are the arm's on any provider.
	if t := a.Agent.PromptTemplate; t == nil || t.Use == "" || t.Use == "auto" {
		c := *a
		dis := disabledTemplates(t)
		c.Agent.PromptTemplate = nil
		if ollamaNative(a.Model.Provider) || len(dis) > 0 {
			c.Agent.PromptTemplate = &PromptTemplate{Use: "auto", Disabled: dis}
		}
		a = &c
	}
	b, err := json.Marshal(a)
	if err != nil {
		panic(err) // the struct holds only plain values
	}
	var v any
	json.Unmarshal(b, &v)
	out, _ := json.Marshal(v) // maps marshal with sorted keys
	return out
}

// hash is the arm's identity: its resolved content without its name.
func (a *Arm) hash() string {
	var v map[string]any
	json.Unmarshal(a.Resolved(), &v)
	delete(v, "name")
	delete(v, "requires")
	if ag, ok := v["agent"].(map[string]any); ok {
		if t, ok := ag["prompt_template"].(map[string]any); ok {
			delete(t, "file_name")
		}
	}
	b, _ := json.Marshal(v)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

// Diff returns the fields in which two resolved arms differ, as
// "field: a -> b" lines, sorted. The name is not compared.
func Diff(a, b *Arm) []string {
	fa, fb := map[string]string{}, map[string]string{}
	var va, vb map[string]any
	json.Unmarshal(a.Resolved(), &va)
	json.Unmarshal(b.Resolved(), &vb)
	delete(va, "name")
	delete(vb, "name")
	flatten(va, "", fa)
	flatten(vb, "", fb)
	delete(fa, templateTextKey)
	delete(fb, templateTextKey)
	keys := map[string]bool{}
	for k := range fa {
		keys[k] = true
	}
	for k := range fb {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		x, okx := fa[k]
		y, oky := fb[k]
		if !okx {
			x = "(not stated)"
		}
		if !oky {
			y = "(not stated)"
		}
		if x != y {
			out = append(out, fmt.Sprintf("%s: %s -> %s", k, x, y))
		}
	}
	sort.Strings(out)
	return out
}

func flatten(m map[string]any, prefix string, out map[string]string) {
	for k, v := range m {
		key := k
		if prefix != "" {
			key = prefix + "." + k
		}
		if sub, ok := v.(map[string]any); ok {
			flatten(sub, key, out)
			continue
		}
		b, _ := json.Marshal(v)
		out[key] = string(b)
	}
}

// Values returns every stated value of a resolved arm by its dotted field
// name, as text. The keys are those of Origins.
func Values(a *Arm) map[string]string {
	var v map[string]any
	json.Unmarshal(a.Resolved(), &v)
	delete(v, "name")
	out := map[string]string{}
	flatten(v, "", out)
	delete(out, templateTextKey)
	return out
}

// templateTextKey is a custom template's text, shown by its sha256.
const templateTextKey = "agent.prompt_template.text"

// sortedTrue lists a set's members in order.
func sortedTrue(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		if v {
			out = append(out, k)
		}
	}
	sort.Strings(out)
	return out
}
