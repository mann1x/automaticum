# 030 — Configuration

**Status:** draft 0.36, 2026-12-13.

## 1. Rules

**Decided by the owner (2026-10-12):** configuration is **TOML**, and tasks
live in this repository under `tasks/`. Large external suites are fetched at a
pinned version, not vendored.

- Files are declarative, versioned, validated on load, and resolved into the
  run record.
- **No environment-variable knobs.** Anything that changes behaviour is a
  field in a file or an explicit argument that is recorded.
- Unknown fields are an error, not a warning. A typo must not become a silent
  default.
- Validation is a command (`automaticum arm validate`, `task verify`,
  `doctor`) and runs before anything is queued.

**Decided by the owner (2026-10-13):** the daemon reads **one configuration
directory, given by `--config`**. Lanes and endpoints hold addresses and
device bindings, so that directory is local to an installation and is not
tracked; the repository carries `examples/config/` with neutral values.
**Decided by the owner (2026-10-29, D118):** the installation's arms and
model catalogue are in that directory too, beside its lanes and endpoints:
they are what an installation runs, not part of the harness. The
repository is the program; it carries no arm or model of anyone's
experiments, only examples. Tasks are tracked. An arm names an endpoint and
never an address.

```
<config>/                 local, not tracked
  automaticum.toml        daemon: data root, archive root and archive age (080 §5), bind address, token, [notify] webhook, command and events (050 §2)
  lanes/*.toml
  endpoints/*.toml
  arms/*.toml             the installation's arms (D118)
  models/*.toml           what each model tag is (family, size, variant) (D118)
examples/config/          tracked: a configuration to copy, with neutral values;
                          its arms/ (base.toml, the stub arms) and models/ (the
                          stub model) are also what the harness's own tests use
tasks/<suite>/<task>/task.toml   tracked
images/                   tracked: base and language layer definitions
runner/sdk/<build>/       tracked: one SDK build's manifest, lockfile and pinned bundle hash
campaigns/*.toml          tracked (milestone 4)
suites/*.toml             tracked (milestone 5): source, pinned version, scorer
```

**Decided by the owner (2026-11-09, D144):** the running daemon reads the
directory again whenever it changes (`watch_config`, on unless `false`),
on SIGHUP and on `automaticum config reload`, with the checks of the start;
a directory that does not load leaves the configuration in force whole.
What it reloads and what waits for a restart is in 050 §6. Arms, models and
tasks need no reload: each run reads them when it starts (050 §6).

**Decided by the owner (2026-11-12, D148):** every number a detector or a
measure decides with is a threshold whose default is the SDK's own value
where the SDK has the rule, else the owner's, and says which
(`automaticum detect --thresholds` lists them). An installation overrides
any of them in `automaticum.toml`'s `[thresholds]` table
(`"reasoning_block.max_repeat" = 15`); a name no threshold has, a count
that is not whole or a value below zero refuses the directory. A reload
takes a change. The analysis of every run and every `detect` read with the
installation's values, and one `detect` may override them again with
`--threshold` (070 §3.3). Thresholds are not part of an arm: what changes
the run itself, the guards the SDK runs, is already stated in the arm's
`[guards]`; a threshold here only changes how a run is read, so it belongs
to the installation and to the read, and every read records the values it
used.

## 2. Lanes

Name, host, image (base plus language layers), resource limits, the GPU devices
it is bound to, the endpoints it may use, concurrency (default 1), labels
(`gpu=...`, `os=windows`).

A lane has a state: `idle`, `running`, `paused`, `draining`, `offline`,
`quarantined` (repeated infrastructure failures).

**As built (2026-11-01):** `status` shows `idle`, `running`, `waiting` (a
gate holds its next run), `paused` (its run in flight held), `drained` (no
run in flight, nothing starts) and `quarantined` (drained by `lane
quarantine` with the operator's reason, 050 §4). A lane that is draining
shows `running` with `drained: true` until its run ends. Not built:
`offline`.

**As built (2026-11-01):** a lane's file may also say `labels` (matched
against a run's `requires`, D122), `busy_command` and `busy_timeout_s`
(D123) and `quarantine_after` (D124, in place of the installation's);
`automaticum.toml` may say `quarantine_after` (10 unless set, 0 never),
and its `[notify] events` takes `lane`. An arm may say `requires` (D122);
it is left out of the arm's identity.

**As built (2026-12-04, D160):** a lane's file may say `cpuset` (`"0-15"`,
`"0-3,8"`: CPU numbers and ascending ranges, as Docker's `--cpuset-cpus`
takes them; checked when the configuration loads, while whether the host
has those CPUs is the engine's to say when the container is made). The
run's container is pinned to those CPUs beside the `cpus` quota, and so is
the oracle at the end of the run and in a rescore; the run records it
(`container.cpuset`, `run show`), and `lane show` and `lane ls` show it.
Unset, a lane's containers may use any CPU, as before.

## 3. Images

- **No SDK in any image** (D66): the SDK build an arm names is provisioned
  apart and mounted when the run starts (040 §3.1), so one image serves
  every build and switching builds rebuilds nothing.
- **One slim base:** the runner, Node, git, the common shell tools the agent's
  tools call, and the sandbox prerequisites (user namespaces on Linux need a
  sysctl on some hosts).
- **One layer per language toolchain**, composable. A task declares the layers
  it needs; the daemon builds or pulls the composition and records the digest.
- Each language layer also carries that language's **language server**, used
  to give the agent diagnostics after edits (040 §6). As built (D149): the
  servers that run on Node are the base's, the others their layer's, all
  under the runner's prefix (040 §6.1.2).
- Images are built by automaticum from definitions in this repository,
  reproducibly, and are pinned by digest in every run record.

**Decided by the owner (2026-10-12):** the first language layers are **C#
(dotnet), C/C++, Python, TypeScript/Node, Go and Rust**. C# is a primary
language. Java, PHP and Ruby follow. (See the note on this decision in
`decisions.md`, D15.)

## 4. Endpoints

Configured separately from lanes: kind (Ollama, xOllama, opencoti, llama.cpp,
any OpenAI-compatible, cloud), base URL, credentials by reference, log source
(local journal, agent mode on the endpoint's host, or an API), how to probe it,
how to ask it to load or unload a model, capacity (sessions served at once).
As built, an endpoint file's `kind` is `ollama`, `xollama`,
`openai-compatible` or `llamacpp` (an OpenAI-compatible llama-server, the
SDK's provider of that name); a mode C cell's endpoint is not a file but
passed on the command line (065 §3.1).

- A **capability probe** per kind, and a **real generation probe**: a
  successful pull of a cloud tag proves nothing; one token does.
- Detection of what the endpoint did to us: admission refusals (429 with
  Retry-After), context-size errors, evictions, a restart mid-run, an
  auto-update that changed the binary.
- Health is never probed in a way that disturbs a busy server.
- An endpoint may be shared by lanes on different hosts; the scheduler respects
  its capacity.
- An endpoint may be **given by the caller** for one cell (mode C, 065). It is
  probed and gated like any other, and automaticum never loads, unloads, starts
  or stops anything on it.

**Decided by the owner (2026-10-13), D79:** an endpoint of kind `ollama` or
`xollama` may state `unload_others = true`. Before a run starts, the daemon
then asks the server to drop any other model it holds in memory and waits
until it has, so that arms on different models can follow each other on one
device. It is off unless stated, because on a device shared with other work
it pushes that work's model out. The model the run uses is never dropped,
and the models dropped are in the run's record (`unloaded_before_run`).
Without the switch the gate `free` waits, as before.

### 4.1 The model catalogue

`<config>/models/*.toml`, one file per model tag (D70, D118): `tag`, `family`,
`size`, `variant`, and optionally `lineage`, `digest` (a pin to one build of
the tag) and `notes`. It says what a tag **is**, in the owner's words. An
arm names a tag and never repeats this; every arm on a tag gets the same
identity, and an arm's own identity does not change when an entry does.
An unknown field is an error; a tag described in two files is an error.

**Decided by the owner (2026-10-29, D118):** the catalogue, like the
arms, is the installation's and lives in its configuration directory
(§1); the daemon and the command line read arms and models from there
only. Where an arm file lives is not part of its identity: an arm moved
out of the repository keeps its id. A new installation starts from a copy
of `examples/config/`, whose `arms/base.toml` is the template its own arms
extend.

**Decided by the owner (2026-10-13), D80:** `family` and `size` may be left
empty. On an endpoint of kind `ollama` or `xollama` they are then read from
the weights file through the server (the base model's name without its
size label, and the size label), and the run's record lists them as
`queried`. What the entry states is never replaced. The `variant` is never
read from anywhere: no file can say what a merge is called.

### 4.2 What an endpoint runs on

An endpoint file may hold a `[hardware]` table: `gpu`, `vram_gb`, `notes`
(D72). It is the owner's declaration and is recorded in every run as
declared. Endpoint files hold addresses and stay untracked (§1).

**As built (2026-11-02):** an endpoint that charges for its tokens may
hold a `[price]` table: `currency` (required in the table),
`input_per_mtok`, `cached_input_per_mtok` and `output_per_mtok`, what a
million fresh prompt, cached prompt and completion tokens cost. No price
is assumed: an endpoint without the table charges nothing. Every run
records the table as it was declared when the run started (its inference
facts, `price`), and its analysis gives `cost.money` (070 §2).

### 4.3 A server already running

**Decided by the owner (2026-11-12), D146:** "it must read all the
aliases, it's ridiculously complex to start a new arm, this whole process
must be made much easier and automated, including asking the idempotency
key". As built:

- **Every name a server answers to.** The probe takes the arm's model when
  `/v1/models` lists it as a model's `id` **or** among its `aliases`, or,
  for a `llamacpp` endpoint, in `/props` `model_alias` (comma-separated
  when the server has several). A llama-server started with several
  aliases lists them all and gives the first in sorted order as the `id`,
  so a path alias wins over the tag; matching the `id` alone skipped two
  batches of ten runs on 2026-11-12. A refusal names every name the server
  answers to. `automaticum endpoint models` lists them all.
- **`forward_to`.** A server that listens only on loopback cannot be
  reached from a lane's container. An endpoint may state
  `forward_to = "127.0.0.1:<port>"`: the daemon then listens on
  `base_url`'s address and port, the Docker bridge's gateway
  (`172.17.0.1`), and forwards each connection to it, in place of a
  forwarder run by hand. `forward_to` must be a loopback address with a
  port; `base_url` must then name a non-loopback address of the host with
  a port; one address forwards to one server. The forwards follow the
  configuration (started and stopped by a reload, D144); one that cannot
  listen is logged, named by the reload (`unforwarded`) and in
  `config show`, and tried again every 30 s. A connection open when a
  forward stops is left to finish.
- **`automaticum run server`** runs tasks against a server already
  running, in one step:
  `automaticum run server --url http://127.0.0.1:8244 --task custom/manic_miner --extends <arm> -n 10 --wall-s 1800`.
  It asks the server for `/v1/models` and `/props`; takes the one name it
  answers to that is not a path as the tag (`--model` names another);
  reuses an endpoint already there for the same address, or writes
  `endpoints/server-<port>.toml` (kind `llamacpp` when `/props` answers,
  else `openai-compatible`); for a loopback address, sets `base_url` on
  the bridge's gateway and `forward_to` unless the server already answers
  there; picks an idle lane (one that may already use the endpoint first;
  `--lane` names one) and adds the endpoint to its `endpoints` list,
  keeping every other line; and writes the arm
  `arms/<extends>-<endpoint>-<tag>.toml`: `extends`, `endpoint`,
  `[model] model`, with `[sampler] owner = "tag"` by default (no sampler
  is sent, the server's defaults apply and each run records them from
  `/props` in its endpoint identity; `--sampler arm` keeps the parent's).
  The arm also says, and the command prints, what it changes of the
  parent beyond that: `provider = "openai-compatible"` when the parent's
  is Ollama's, no digest pin when the parent pins its own model's, and a
  `context_window` cut to the server's slot when the parent's is larger.
  An arm already there with the same values is reused; with other values
  it is refused (`--name`). A tag without a catalogue entry is named
  (D71). The command proposes an idempotency key, the arm, the tasks, the
  count, the wall limit and the day, so the same command on the same day
  finds its batch; on a terminal it asks for the key with that default,
  `--idempotency-key` gives one, `--yes` takes the proposal. Then it
  writes the files (endpoint, arm, lane, in that order, each step a
  configuration that loads), asks the daemon to reload, puts everything
  back if the reload is refused, checks that the server answers where the
  containers reach it, and starts the batch, whose preflight (050 §4.1)
  asks the server what each run's gates will ask. `--dry-run` prints the
  plan and the files and writes nothing.

### 4.4 Pause and resume hooks

**Decided by the owner (2026-12-04), D162:** an endpoint's file may say what
`automaticum endpoint pause` and `endpoint resume` (050 §4) do to its server,
written once when the endpoint is set up, so that nobody has to find the
command again at a handoff:

```toml
[on_pause]                       # once every run on the endpoint is held
command = ["systemctl", "stop", "vllm-8311"]

[on_resume]                      # before the server is asked whether it serves
command = ["./hooks/start-vllm-8311.sh"]   # relative to the configuration directory
ready_timeout_s = 1800           # how long it may take to serve the runs' models again

# or a request instead of a command:
# [on_pause]
# url = "http://127.0.0.1:9000/stop"
# method = "POST"                # default POST; GET, PUT, PATCH, DELETE
# body = "{}"
# headers = { Authorization = "Bearer ..." }
```

Each table has exactly one of `command` (an argument list run without a
shell on the daemon's host, a script included; `["sh", "-c", "..."]` gives a
shell) and `url`. A command's environment adds `AUTOMATICUM_ENDPOINT`,
`AUTOMATICUM_HOOK` (`pause` or `resume`) and `AUTOMATICUM_BASE_URL`; it runs
in the configuration directory and succeeds on exit 0. A request succeeds on
an answer of 2xx. `timeout_s` bounds either (default 600); `ready_timeout_s`,
on `[on_resume]` only, bounds the wait for the server after it (default
1800). A command may leave the server running in the background: it is not
waited for once it has ended. The output of the last hook is kept and shown
by `endpoint pause|resume` and `status`. The defaults are the harness's
first choice, set when the hooks were built; an installation states its own
where its server takes longer. A hook is only a hook: automaticum does not
manage, supervise or restart the server beyond running it. An endpoint with
neither hook is paused the same way, and its server is the operator's to
free and start again.

## 5. Arms

Every parameter that has had to be varied or verified is an arm field.

**Model and provider:** provider, model, base URL, model digest pin, context
window (including the lead agent's `num_ctx`), output budget, thinking level and
budget, sampler (temperature, top-p, top-k, min-p, repeat penalty,
repeat-last-n, presence penalty, seed) and its name, stop sequences.

**Ownership** is stated for the sampler and for thinking: `tag` (send nothing;
the model tag's own values apply) or `arm` (send these, and verify they were
sent). An arm that leaves ownership unstated fails validation.

**Agent:** prompt template family, system prompt variant, mode (plan or act),
tool selection, tool result cap, read limit, max iterations, mistake limit,
retries, timeouts (run, idle, per request), compaction (strategy, thresholds,
council, continuation), change protocol, edit verification, task-progress
interval, each guard individually (reasoning loop, tool-intent, struggle
detector, stalled-check, no-tool-call nudge, unreadable-call repair),
escalation (expert model, limits, close-after), sub-agents (enabled, nodes,
window share, swarm, teammates), sandbox mode, skills, media tools, Jev,
library, memory, checkpoints, diagnostics after edits, approval policy and the
scripted user (040 §6). The editor's language servers are `[agent.lsp]`
(D149): `enabled` gives `ask_lsp`, the extension's `check_file` and the
diagnostics after edits, `diagnostics_after_edits = false` keeps the tools
and drops the third; left out or off, the arm keeps the identity it had
before the field existed (040 §6.1.2). The browser is `[agent.browser]`
(D150): `enabled` gives `browser`, `render_image` and `transform_image` on
the lane's Chrome, with the same identity rule (040 §6.1.3). The prompt
template is `[agent.prompt_template]` (D155): `use` is `auto` (the
extension's choice, with the model's family asked of an Ollama or xOllama
server; also when the field is left out), `default` (default.md alone), a
template's name (that template over default.md, whatever the model) or
`custom` with `file`, a template of the installation's own, relative to the
configuration directory, whose content (not its path) is the arm's. An arm
on Ollama or xOllama left on `auto` names it, so it changed identity on
2026-11-19 (it now asks the server); on any other provider `auto` is the arm
it was (040 §6.1.4). With `auto`, `disabled` lists templates the choice
leaves out by name, as the extension's On checkbox does (D157; never
`default`, never with another `use`); it is the arm's, lower-cased and
sorted, and an empty list leaves the arm as it was.

**Harness:** SDK build, runner version, image, oracle version, task version.

### 5.1 No defaults for interventions

**Decided by the owner (2026-10-12):** every guard and every compaction setting
must be stated in the arm or in a parent it extends. A missing one fails
validation. There is no built-in "evaluation" or "product" profile.

A reasoning-loop guard or a compaction that hides a loop makes a different arm.
The basis records each setting, and reports show which runs had a guard fire.
For a test of what the model does, the arm states them off.

**Decided by the owner (2026-10-23):** `guards.stop_on` is stated too (D99,
D100): the guard trips that end the run, each a guard (`loop_detection`) or a
guard and a phase (`nudge.non_convergence`; a nudge's phase is which nudge).
The first trip it names ends the run, and the run is `FAIL` with the guard in
its reason; the oracle still runs and its answer is kept. An empty list
stops nothing: the guards act as the SDK ships them. A name the SDK does not
announce is refused (the guards and phases of 4.100.259 are in
`internal/config/arm.go`, `guardPhases`). An empty list is left out of the
resolved arm, so arms resolved before the field existed keep their
identity. Every run counts its guards' trips (`guard_trips.<guard>.<phase>`,
070).

**Decided by the owner (2026-11-03, D135):** `stop_on` may also name a guard
of the harness itself, without a phase: `repetition_guard` (070 §4,
`HarnessGuards` in `internal/config/arm.go`). Such a guard observes on
every arm: the analysis records where it would have tripped. Only an arm
whose `stop_on` names it is stopped, by the daemon, which reads the run's
stream as `detect` reads a run in flight (every 10 seconds) and ends the
run at the guard's first trip: `FAIL`, "stopped at repetition_guard: …",
with the oracle still run, as for an SDK guard. The runner is not told; the
SDK never announces it.

**Decided by the owner (2026-10-25, D108; was O23):** the SDK's
reasoning-loop guard asks the host, after
`reasoningLoopDetection.maxConsecutiveTrips` turns cut one after another (3
in the SDK; a turn that is not cut starts the count again), whether the
run ends (`onReasoningLoopLimitReached`). Every arm states
`guards.reasoning_loop.max_consecutive_trips` (the base the SDK's 3, which
is left out of the resolved arm, so the arms from before keep their
identity; any other number is part of it), and `stop_on` alone gives the
answer: the run ends only when it names `reasoning_loop.aborted` (or the
whole guard). Before D108 the runner gave no answer and the SDK ended the
run whatever `stop_on` said (5 of the 39 pool runs). The SDK releases to
4.100.262 do not pass the host's answer on (X9): until one does, a run the
SDK ends at the limit against the arm is `INVALID` (040 §7.1).

**Decided by the owner (2026-10-23):** how much of the model's earlier
reasoning goes back in the history is stated in every arm (D103), as the
plugin offers it: `thinking.reasoning_history` is `auto`, `all` (every
earlier block), `last` (the latest block only) or `none`, and
`thinking.reasoning_inline` says whether `auto` may fold the last block into
the reply text, as `<think>…</think>`, when the server's template drops the
reasoning field. Under `auto` the SDK asks the endpoint what its template
does with prior reasoning and sends the last block only where it is
rendered; providers it cannot measure keep their earlier behaviour. The base
arm states `auto` and `true`, the plugin's defaults. The SDK does the same
when told nothing, so that pair is left out of the resolved arm and arms
resolved before the fields existed keep their identity; any other choice is
part of it. Both are the client's settings, whoever owns thinking.

**Decided by the owner (2026-12-11):** an arm that owns thinking may state
`thinking.budget_message` (D164), the plugin's "Thinking budget message":
the text the server puts in the model's reasoning when its thinking budget
runs out. The runner sends it as the SDK's sampling `thinkBudgetMessage`
(llama-server and opencoti receive `reasoning_budget_message`, Ollama
`think_budget_message`) whoever owns the sampler, and hands it to the SDK's
capped-thinking and struggle checks (040 §4). Left out, none is sent and
the server's own, or the one the model tag declares, applies; so an arm
without it keeps its identity, and one with it is another arm. It is refused
where thinking is the tag's or off, and when it is only blanks. The effort
is turned into a budget in tokens by the SDK, as in the plugin (a share of
the output limit: max 4/5, high 1/2, medium 1/4, low 1/8, minimal 1/16 on
llama-server and opencoti; Ollama is asked); `run show` prints the number
(070 §2).

**Decided by the owner (2026-12-11):** every setting of the plugin that
reaches an agent session is an arm setting or a stated difference (D164;
the whole table, setting by setting, is `docs/audit/2026-12-11-plugin-settings.md`).
Beside the budget message, an arm may state: `thinking.level`, the plugin's
"Reasoning effort", the model's own level (sampling `reasoningLevel`: Ollama
`think: <level>`, OpenAI-compatible `reasoning_effort`), which is not
`thinking.effort` (its "Thinking budget"); `model.request_timeout_s`, its
"Request Timeout" (the provider configuration's `timeoutMs`, applied by the
SDK on Ollama and xOllama only, so refused elsewhere); `sampler.num_keep`
(`n_keep` on llama-server) and `sampler.num_gpu` (Ollama only);
`agent.tool_result_format`, "Tool Results" (`text` or `json`);
`agent.read_limit`, the "Read size limit" (0 switches the refusal of
oversized reads off); `agent.language`, "Preferred Language", one of the
plugin's language keys, which adds the extension's own two lines to the
system prompt; `[agent.notices]`, the generation notices of opencoti and
xOllama (`enabled`, `think_steps`, `answer_steps`, `think_templates`,
`answer_templates`, the SDK's limits: steps 1 to 99, at most four of each);
and the compaction prompts `compaction.summary_prompt`,
`full_summary_prompt`, `thinking_summary_prompt`, `council_writer_prompt`,
`council_critic_prompt`, `council_synthesizer_prompt` and
`capped_thinking_prompt`, where a prompt template's `# compaction: <id>`
section comes first, as in the extension. Each left out sends nothing, so
the SDK's own value applies and the arm keeps its identity. Settings of the
editor's own (the terminal, the Library, Memory, the media endpoints) and
those that need several agents or a person to approve (PolyKV, parallel
sessions, the change protocol's proposed check) are **Open** (O41): the
table says which.

**Decided by the owner (2026-12-13):** the output cap and the thinking budget
are the plugin's by default, and an arm that states its own is allowed but
never silent (D165). `model.output_tokens = 0` leaves the cap to the SDK's
own rule from the context window, and an effort with no
`thinking.budget_tokens` leaves the budget to the SDK's rule from the effort
and that cap, as in the plugin. An arm that states `model.output_tokens`
above 0 or `thinking.budget_tokens` gets one line per value,
`OVERRIDE: output cap 32,000 tokens, stated by the arm (plugin default: ...)`:
first in `automaticum run show` and at the head of `automaticum compare` and
`automaticum report batch` (per arm), and as a warning when
`automaticum run start` queues it. Nothing is refused. The lines are worked
out from the arm each run recorded, so a run from before this decision shows
them too.

### 5.2 Extending and resolving

- An arm file may **extend** another and override fields. The resolved arm is
  what is stored, with the origin of every value.
- `automaticum arm diff A B` prints exactly the fields that differ.
- An arm's identity is the hash of its resolved content, so two files that
  resolve to the same values are the same arm.
- **As built in milestone 2 (not an owner decision):** an arm file that only
  exists to be extended carries `template = true`. A template may leave values
  unstated, has no identity and is never run; the mark is not inherited, so
  every arm that extends it is checked whole. `base.toml` (in
  `examples/config/arms/`, copied into each installation) is one.
- A child that switches a feature off (loop detection, compaction, the
  protocol, task progress, thinking or sampler ownership by the arm) also drops
  the settings of that feature it inherited. Settings stated beside the switch
  in the same file stay an error.

### 5.3 Conditions an arm accepts

**Decided by the owner (2026-10-13), D73:** a run whose model is loaded
again in its middle, or sits only partly on the GPU, is `INVALID`
(070 §4.1). An arm that tests exactly that says so:

```toml
[accepts]
model_reload = true
partial_gpu = true
```

Each is false when left out. An arm that states one is another arm, with
another identity; an arm without the section keeps the identity it had.
With `partial_gpu`, the `gpu_residency` gate lets the run start with the
model partly on the GPU.

## 6. Campaigns

A campaign is data: batches, their order, interleaving, gates in addition to
the built-in ones, and stop conditions (after N consecutive `PASS`, on the
first `INVALID`, at a time). See 050.

**As built (milestone 4, 2026-10-14):** `campaigns/<name>.toml`, tracked;
unknown fields are errors.

```toml
description = "A against B overnight"

[stop]                       # the whole campaign; optional
at = 2026-10-15T08:00:00+02:00

[cohort]                     # optional (D120): every batch is a cell of it
name = "temperature"
variable = "sampler.temperature"   # a basis fact or an arm field (020 §5)

[[batch]]                    # in order; each starts when the one before has ended
name = "ab"
arms = ["arm-a", "arm-b"]
tasks = ["custom/manic_miner"]
runs = 10                    # runs of each arm on each task
order = "interleaved"        # or "blocks"
lane = "lane-1"              # optional

[batch.stop]                 # this batch only; optional
after_consecutive_pass = 5   # every arm's last 5 finished runs passed
on_invalid = true            # the first INVALID run
at = 2026-10-15T06:00:00+02:00
```

No stop condition holds unless the file sets it. `after_consecutive_pass`
in a batch of several arms means that the last N finished runs of every arm
passed; the N is the file's. A batch's condition ends the batch and the
campaign goes on; the campaign's own `at` ends everything, and its other
conditions, met in any batch, end the campaign.
