# The runner: protocol 15

The runner is a Node program that runs **one** agent session for one run,
inside the lane's container, and exits. The harness (`internal/run`) writes
its job and reads what it prints. Spec: `docs/specs/040-runner.md`.

**State on 2026-10-13:** run against SDK release 4.100.250 and the stub model
server: a scripted session that reads, edits and checks a file ends
`completed` and the harness's oracle passes. `wire.mjs` and `session.mjs`
also have tests that need no SDK (`node --test`). zod is pinned in
`package.json` to the version the SDK was built with; see the note there.

**Protocol 2 (2026-10-14):** the job may carry the task's scripted user
(`user`), and the runner prints a `user` line for each of its answers and
actions (040 §6.2). A job of protocol 1 is refused by a protocol 2 runner
and the other way round, so an old image never plays a script by
ignoring it.

**Protocol 3 (2026-10-14):** stage 2 of the scripted user. Approval goes by
the extension's categories (the job's `user.categories`, filled by the
harness), with the extension's sentences for a denial; a script may switch
the mode, answer a plan, and restore a checkpoint's messages, which forks
the session (D86). The job may ask for the workspace to be a git
repository (`workspace_git`). A stage-1 runner would play such a script
wrongly, so the number went up.

**Protocol 4 (2026-10-23):** guard trips. The runner notes every trip of a
guard the SDK announces (`guard_trip`), and an arm with
`guards.stop_at_first_trip` ends the run at the first one (D99) with the
outcome `guard_stop`. A protocol 3 harness would not know that outcome.

**Protocol 5 (2026-10-23):** the arm says which trips stop the run:
`guards.stop_on` lists guards or guard.phase pairs (D100), in place of the
true/false `stop_at_first_trip`. A protocol 4 runner would not read the list
and would stop nothing.

**Protocol 6 (2026-10-23):** the arm's `thinking.reasoning_history`
(`auto`, `all`, `last` or `none`) and `thinking.reasoning_inline` go to the
SDK in the provider configuration (`reasoningHistory`, `reasoningInline`):
how much of the model's earlier reasoning the history sent back carries
(D103). The resolved arm leaves them out when they are `auto` and `true`,
which is what the SDK does unasked. A protocol 5 runner would ignore a
stated choice, so the number went up.

**Protocol 7 (2026-10-23):** the job may ask for the request capture
(`save_model_requests`, D104): the runner passes the SDK's
`saveModelRequests` with responses, writing one file per model request and
one per response under `requests/` in its output directory, as the plugin's
"Save model requests" does, and notes `capture`. The harness keeps the
directory as the `model_requests` blob. Off unless the batch was started
with it; an SDK before 4.100.261 writes nothing.

**Protocol 8 (2026-10-25):** the arm's
`guards.reasoning_loop.max_consecutive_trips` goes to the SDK as
`execution.reasoningLoopDetection.maxConsecutiveTrips` (left out of the
resolved arm, and so of the job, when it is the SDK's 3), and the runner
answers the SDK's `onReasoningLoopLimitReached` from `stop_on` (D108; see
"Guard trips"). A protocol 7 runner would ignore both, so the number went up.

**Protocol 9 (2026-10-25):** the runner and what it runs on live under its
own prefix, `/opt/automaticum`, kept off the PATH of the agent's commands
(D113). The harness starts it as `/opt/automaticum/bin/node`; in the base
image that is a link to the image's Node. A lane layer on a task's own
image (066) brings Node and ripgrep there, and the runner makes the SDK's
own calls of `rg` find it (`tools.mjs`, before the SDK is imported), while
the agent's shell finds only the image's tools; its `prepared` note says
which were found (`private_tools`). An older image has no
`/opt/automaticum/bin/node`, so the number went up.

**Protocol 10 (2026-11-04):** bytes arriving on a model response are
activity. While they arrive the runner notes `receiving` (`seq`, the
request; `bytes`, read so far) at most every 10 s, so the harness's idle
limit does not run out on a request that is alive but slow: keepalive
comments, or a proxy holding the answer while it retries (D138). The wire
capture adds each request's first body byte (`t_first_byte`,
`ms_first_byte`) and what the endpoint said of it (`endpoint_meta`, D139).
A protocol 9 runner would let such a run go idle, so the number went up.

**Protocol 11 (2026-11-12):** the editor's language servers (040 §6.1.2,
D149). An arm with `[agent.lsp] enabled = true` gets `ask_lsp` (the SDK's
own tool, on the runner's language servers, `lsp.mjs`), the extension's
`check_file` reading their diagnostics (it replaces the SDK's syntax check
by name), and, unless `diagnostics_after_edits = false`, the diagnostics an
`editor` or `apply_patch` call introduced appended to its result
(`editor.mjs`). The servers are the image's, under
`/opt/automaticum/lsp`; those of the workspace's languages start with the
session. The `prepared` note carries `lsp` (null without the field): the
tools, whether the diagnostics after edits are on, the servers started and
every server with its languages and whether it is installed. Each edit the
diagnostics after edits looked at is an `editor_diagnostics` note (`tool`,
`targets`, `before`, `after`, `block_chars`, `balance_chars`, `regressed`);
what a server failed at is an `lsp_error` note (at most 20 from the host),
and a failure of the hooks themselves `editor_diagnostics_failed`. An arm
with `[agent.browser] enabled = true` (040 §6.1.3, D150) gets the SDK's
`browser`, `render_image` and `transform_image` on the extension's drivers
(`browser.mjs`) and the image's Chrome under `/opt/automaticum/browser`;
the `prepared` note carries `browser` (null without the field: the tools,
the Chrome found, whether Mermaid is there), and what the tools failed at is
a `browser_error` note. A protocol 10 runner would ignore either field, so
the number went up.

From SDK release 4.100.277 (still protocol 11, D152): on a build that
exports them, the language-server host, `check_file`, the diagnostics after
edits and both Chrome drivers are the SDK's own (`createLspHost`,
`createDiagnosticsCheckFileTool`, `createEditorDiagnosticsHooks`,
`createChromeBrowserDriver`, `createChromeRenderDriver`, X15), chosen in
`host.mjs`, given the image's servers and Chrome; an older build gets
`lsp.mjs`, `editor.mjs` and `browser.mjs`. The `prepared` note's `lsp` and
`browser` gain `source` (`sdk` or `runner`); the notes are the same either
way (the SDK hooks' trace is written as the `editor_diagnostics` note).
Nothing in the job or the last line changed, so the number did not.

**Protocol 12 (2026-11-19):** the prompt template (040 §6.1.4, D155). The
arm's `agent.prompt_template` chooses the system prompt and tool
descriptions (`template.mjs`): `use` "auto" (also when the field is left
out) is the extension's choice, the SDK's `resolveSessionPromptTemplate`
asking an Ollama or xOllama server for the model's family through the
wire's fetch (so the `/api/show` is in `wire.jsonl`); "default" is
default.md alone; a template's name is that template over default.md
whatever the model; "custom" is the job's `text` (the arm's file, read by
the harness) over default.md. A name no source has, or a custom file that
does not parse, ends the run `refused`. A `prompt_template` note carries
the SDK's one line (`message`) and what the `prepared` note's
`prompt_template` carries: `use`, `name`, `file_name`, `source`,
`overlaid`, `family` (the server's answer, null when none), `lookup`
(`asked`, `not_asked`, or `not_in_build` before 4.100.260), and `sha256`
for a custom file; `prepared` also has `model_family_looked_up`,
`model_family` and `prompt_template_warnings`. A protocol 11 runner would
ignore the field, so the number went up.

**Protocol 13 (2026-11-20):** the template's check and templates left out
(040 §6.1.4, D157). With `use` "auto", the arm's
`agent.prompt_template.disabled` is passed to the resolver as
`disabledTemplateNames`, always, an empty list included, so the global
settings file never decides it; a build before 4.100.288 does not read it,
and the runner leaves those templates out itself (by name, `default`
never). `prompt_template` (in its note and in `prepared`) gains `disabled`
and `disabled_by` (`sdk` or `runner`) when the list is not empty.
`prepared` gains `prompt_template_check`: `checked` (false on a build
without `validatePromptTemplate` or when no template applies), `problems`
(the SDK's warnings on the rendered template: `code`, `section`,
`message`) and `files` (`errors`: template files that did not parse,
`file_name`, `source`, `message`; `warnings`: those on files that did, with
their `code` and `section`). A new note `prompt_template_tools`, at the
first request and whenever the set of tools changes: `template`, `tools`
(how many the request offers) and `uncovered` (those no section of the
template describes). A protocol 12 runner would ignore `disabled`, so the
number went up.

**Protocol 14 (2026-11-21):** the run's own seed (040 §6.1.5, D159). The
job's `seed`, from the batch's seed list, is sent as the sampler's `seed`
with every request: in the arm's sampling when the arm owns the sampler,
and alone in the provider configuration when the model tag owns it (the
harness refuses an arm that states `sampler.seed` of its own). The
read-back compares it as part of the sampler either way, so an SDK that
dropped it ends the run `invalid`. `prepared` gains `seed` (the number, or
null). A protocol 13 runner would ignore the field, so the number went up.

**Protocol 15 (2026-12-11):** the thinking budget message (D164). An arm
that owns thinking may state `thinking.budget_message`: the runner puts it
in the provider configuration's sampling as `thinkBudgetMessage` (sent to
llama-server and opencoti as `reasoning_budget_message`, to Ollama as
`think_budget_message`), whoever owns the sampler, and in compaction's
`cappedThinkingBudgetMessage`, which the SDK's capped-thinking and struggle
checks read. The plugin keeps the message in its stored provider settings,
which a session started with `storedProviderSettings: "ignore"` never
reads, so both places are needed. The read-back compares it on its own
line (`thinking.budget_message`), so an SDK that dropped it ends the run
`invalid`; a message the session has that the arm does not state is
reported too. The plugin's other session settings (D164) come in the same
protocol: `thinking.level` (sampling `reasoningLevel`), `sampler.num_keep`
and `num_gpu`, `model.request_timeout_s` (`providerConfig.timeoutMs`),
`agent.read_limit` (`providerConfig.tools`), `[agent.notices]`
(`providerConfig.notices`), `agent.tool_result_format`
(`toolResultFormat`), `agent.language` (the extension's "Preferred
Language" lines appended to the system prompt, counted in
`system_prompt_sha256`) and the compaction prompts, a rendered template's
`compaction` sections first. Each stated one is read back. A protocol 14
runner would ignore the fields, so the number went up.

## In

`node runner.mjs /job/job.json`, with three mounts: `/job` (read-only),
`/workspace` and `/out`.

| field | meaning |
|---|---|
| `protocol` | 3 |
| `run_id`, `session_id` | the run, and the session id made beforehand |
| `arm` | the resolved arm (`automaticum arm show <arm> --json`) |
| `endpoint` | `name`, `kind`, `base_url` as the container reaches it, `api_key` if any |
| `prompt`, `default_answer` | the task's prompt; what the default user answers to a question |
| `user` | the task's scripted user (`[user]` of `task.toml`, 040 §6.2), with each rule's `times` stated and `categories`, the extension's approval categories and their tools; absent, every tool runs without asking and every question gets `default_answer` |
| `workspace_git` | make the workspace a git repository before the session starts, its seed one commit: the SDK's checkpoints are commits. True unless the task says `[workspace] git = false` (D87) |
| `workspace`, `out` | paths in the container |
| `wall_s` | the wall limit the runner enforces by stopping the agent |
| `sdk_release` | the version the installed SDK package must be: that of the build the arm names, mounted at the runner's `node_modules` (the image holds no SDK) |
| `seed` | the run's own sampler seed from its batch's seed list (protocol 14, D159), sent with every request whoever owns the sampler; absent, none is sent |

## The hold

While a file named `hold` stands next to the job file, the runner waits
before its next model request. It looks before every request, through the
SDK's `beforeModel` hook: the request being answered has finished and its
tools have run, and nothing is cut. It writes a `runner` line with note
`held` when the wait begins, `holding` once a minute, and `released` with
`held_ms` when the file is gone. The wall limit does not run while the run
is held. Inside the process nothing is reset: every counter and guard of
the SDK is the same object before and after. The runner unloads nothing:
freeing the endpoint is the daemon's step.

## Out: standard output

One JSON object per line, each with a time `t` and a kind `k`.

| `k` | content |
|---|---|
| `event` | `event`: one SDK session event, unchanged, errors described by hand |
| `runner` | `note` and its fields: `prepared`, `config_resolved` (the SDK's own report), `wall_limit`, `interactive`, `restored`, `user_action_failed`, `workspace_git` (`head`), `mode_switched` (`from`, `to`, `source` user or agent, `messages`, `compaction_carried`), `receiving` (`seq`, `bytes`: a model response's bytes still arriving, at most every 10 s, protocol 10), `fork` (`from`, `to`, `checkpoint`, `checkpoint_ref`, `workspace`, `messages`, `restarted`), ... |
| `user` | the scripted user: `on` (approval, question, turn, elapsed, completion, plan, resume), `rule` (from 1; 0 for the default), `do`, and what it answered or sent |
| `end` | the last line, see below |

## Out: the output directory

- `wire.jsonl`: one line per HTTP request the SDK made, with the request and
  response bodies whole, their sizes, the response's sha256 and timing
  (`t_start`, `t_headers`, `t_first_byte`, `t_end`). `endpoint_meta` is what
  the endpoint said of the request, when it said anything: its response
  header `x-endpoint-meta`, then every SSE comment
  `: x-endpoint-meta <json>` in the body, in order, each parsed as JSON or
  kept as text (protocol 10, D139). Credentials in headers are replaced by
  `[set]`.
- `data/`: the SDK's data directory for this run.

## The last line

| field | meaning |
|---|---|
| `outcome` | `completed`, `refused`, `invalid`, `wall_limit` or `error` |
| `reason`, `problems` | why, and for `invalid` every setting that did not survive |
| `sdk` | `release` and `package_sha256` as found installed |
| `read_back` | `compared`, or why it was not |
| `agent_end` | how the agent ended, as the SDK says it |
| `claimed_success` | whether the agent ended its task by itself |
| `usage`, `iterations`, `requests`, `questions_answered` | counts |
| `agent_requests_answered`, `agent_error` | how many of the agent's requests (chat requests that offer tools) the server answered with a 2xx, and the agent's last error when it ended in error: none answered and an error end is `ABORTED` (D89) |
| `user` | with a script: `approvals`, `denials`, `questions`, `actions` |
| `guard_stop` | with the outcome `guard_stop`: the trip that ended the run (`guard`, `phase`, `iteration`, `message`) |

| outcome | the harness's verdict | exit code |
|---|---|---|
| `refused`: never started (other SDK release, arm asks for what this protocol cannot do) | `SKIPPED` | 3 |
| `invalid`: the session is not the arm | `INVALID` | 4 |
| `wall_limit` | `TIMEOUT` unless the oracle passes | 5 |
| `guard_stop`: a guard tripped that the arm's `guards.stop_on` names | `FAIL`; the oracle still runs and what it said is in the reason (D99, D100) | 6 |
| `error` | `ABORTED` | 1 |
| `completed` | the oracle decides, unless the agent ended in error with no request answered: `ABORTED` | 0 |
| no last line at all | `ABORTED` | any |

## Mode switches and forks

A switch is done as the extension does it: the runner reads the session's
live messages and compaction state, stops the session, and starts it again
with the same id in the other mode with those messages, then sends the
script's text (for a switch to act without one, the extension's sentence
"The user approved switching to act mode. Continue with the approved plan
now."). A fork restores the checkpoint's messages (and, with `both`, the
files) into a new session `<session_id>-fork<n>`, stops the old one and
follows the new one. One record of the files read
(`capabilities.readReceipts`) serves every session of the run, as the
extension's does, so the read-before-edit guard keeps it across a switch
and a fork. The `fork` note lists what the SDK started again from
nothing (`restarted`). Turns are counted by the runner over the whole run.

## switch_to_act_mode

In plan mode the session has the extension's `switch_to_act_mode` as an
extra tool (`plan.mjs`, ported word for word). When the agent calls it the
run ends, and before the scripted user is asked the runner switches the
session to act mode and sends the extension's continuation sentence, as
the extension does when the session goes idle. A session whose arm starts
in plan mode is interactive for this.

## Guard trips

A guard's action is a `notice` event of the SDK whose `metadata.kind` names
the guard and `metadata.phase` what it did; for a `nudge`, the phase is
`metadata.nudge`, which nudge it was (`guards.mjs` has the table). From
4.100.259 every guard announces its actions: `loop_detection` (`soft`,
`hard`, `stopped`), `reasoning_loop` (`cut`, `aborted`, `removed`, with a
`cause`), `tool_intent_overrun` (`cut`), `nudge` (`no_tool_call`,
`unparsed_tool_call`, `announced_intent`, `non_convergence`,
`silent_repetition`), the completion guards `edit_verification`,
`checklist_close_out` and `team_obligation` (`nudge`), and `struggle`
(`nudge`, `offer`). 4.100.258 announced only `reasoning_loop`,
`tool_intent_overrun` and `nudge`. Every action is a `guard_trip` note
(`guard`, `phase`, `iteration`, `message`, and `cause` or `tool`). The first
trip the arm's `guards.stop_on` names is also a `guard_stop` note, the
session is aborted, and the last line's outcome is `guard_stop`.

The reasoning-loop limit (protocol 8, D108): after
`guards.reasoning_loop.max_consecutive_trips` turns cut one after another
(absent from the job's arm: the SDK's own number, 3), the SDK asks the host
through `onReasoningLoopLimitReached`. The runner answers `stop` only when
`stop_on` names `reasoning_loop.aborted`, `continue` otherwise, with no
guidance, and notes each answer as `guard_limit` (`iteration`,
`consecutive_trips`, `max_consecutive_trips`, `answer`). A `reasoning_loop`
notice with phase `aborted` where the arm goes on, or after another number
of cut turns than the arm states, is a `guard_limit_breach` note and makes
the last line `invalid`: the SDK release did not take the host's answer
(the releases to 4.100.262 do not pass it on from the session's
configuration; 4.100.266 does). From 4.100.266 the notice also says the
limit that applied (`maxConsecutiveTrips`): one other than the arm's is a
breach too.

## What protocol 15 does not do

Escalation, sub-agents and teams, MCP approvals (no arm starts an MCP
server), the rest of the emulation of editor behaviour (mentions,
`@problems`, the visible terminal: 040 §6.1; the Library tools and semantic
search: the audit in 040 §6). An arm that asks for one of the first is
refused; the others are recorded differences.
