# The plugin's settings against the arm (2026-12-11, D164)

**Source:** every setting of the Cerebriline VS Code plugin's Settings view at
release 4.100.316 (the webview's settings components and the extension's
session factory, `buildSessionConfig`), read at the release tag; the SDK
fields from the 4.100.316 build. 4.100.317 changes the extension only (hub,
messaging, terminal profile).

**Columns.** *Arm* is the arm field that states it. *Recorded* is where a run
keeps it: every run records its resolved arm whole, so anything an arm
states is in the record; the column names what `run show` prints beyond
that. *Fixed* is the commit that added the arm field (D164 unless named).

Defaults matter as much as fields: an arm that leaves a setting out runs on
the SDK's own value, the plugin on its own default. Where the two differ the
row says so; the read limit (24,000) and the tool result format (text)
match.

## API Configuration: the model and its server

| plugin setting | arm | recorded / run show | fixed |
|---|---|---|---|
| API Provider, Base URL, API key, Model | `model.provider`, `model.model`, the endpoint's `base_url`, `api_key` | yes / `endpoint`, `model` | before |
| Model Context Window | `model.context_window` | yes / sampling table `context_window` | before |
| Per-Turn Max Output Tokens | `model.output_tokens` (0 = the SDK's rule) | yes / the derived `max_output_tokens`, `thinking budget` line | before |
| Automatic output budget, its share and ceiling | not an arm field: `output_tokens` = 0 is the SDK's automatic budget (96,000 ceiling, as the plugin's default); a stated number is the plugin's manual budget. The share slider has no field | derived `max_output_tokens` | **open** (the share) |
| Request Timeout (ms) | `model.request_timeout_s` (Ollama and xOllama only, as in the SDK; the SDK's 300 s left out) | yes | D164 |
| Tool Results Character Cap | `agent.tool_result_cap` | yes | before. The plugin leaves it blank (the SDK's 32,000); the base arm states 64,000 |
| Enable thinking | `thinking.enabled` (with `owner = "arm"`) | yes / sampling table `thinking` | before. The plugin's Ollama panel starts it off, its OpenAI-compatible panel on |
| Thinking budget (Minimal, Low, Medium, High, Max) | `thinking.effort` (minimal, low, medium, high, xhigh) | yes / `thinking budget`: effort, the tokens it gave and their share of the output limit | before; the tokens shown from D164 |
| Thinking budget: Custom (think_budget, reasoning_budget_tokens) | `thinking.budget_tokens` | yes | before |
| Reasoning effort (the model's own levels) | `thinking.level` | yes / sampling table `thinking … level` | D164 |
| think_budget_message | `thinking.budget_message` | yes / `thinking budget` line, wire-checked | D164 |
| Reasoning replay (Automatic, Last block only, Everything, Nothing) | `thinking.reasoning_history` | yes / `prior reasoning`: what Automatic chose, and why | before (D103); what it chose shown from D164 |
| Inline thinking when the template drops it | `thinking.reasoning_inline` | yes / `prior reasoning` | before (D103) |
| temperature, top_k, top_p, min_p, typical_p, repeat_last_n, repeat_penalty, presence_penalty, frequency_penalty, stop | `sampler.*` | yes / sampling table, wire-checked | before |
| seed | the batch's seed list (`run start --seeds`, D159); an arm may not state one | yes / `seed` | before |
| num_keep (n_keep), num_gpu (Ollama) | `sampler.num_keep`, `sampler.num_gpu` | yes / sampling table, wire-checked | D164 |
| num_predict | `model.output_tokens` (sent as num_predict) | yes | before |
| Tools: one switch per tool | `agent.disabled_tools` | yes | before |
| Refuse oversized reads, Read size limit | `agent.read_limit` (0 = off) | yes | D164 |
| Parallel Sessions, Agent window, PolyKV and its settings | none: a run is one session on its lane | - | **open**: a run of several agents is not supported |
| Generation notices (opencoti, xOllama): thinking and answer notices, steps, templates | `[agent.notices]` (the copy bar is the editor's) | yes | D164 |
| Supports Images, input and output price | the model file and the endpoint's `[price]` (070 §2) | yes | before |
| Custom headers, Azure | not an arm field | - | not needed by any endpoint so far |
| Use different models for Plan and Act | one model per arm; `agent.mode` | yes | before |
| Escalation, Vision, Agents models, subagent and lead sandbox confinement | `agent.escalation`, `agent.sub_agents` refused when on | yes | before: refused, not approximated |
| Images, audio, video, remote terminals, embedding, Jev, web scraping | none | - | **open**: tools of the editor's endpoints; none is on by default |

## Features

| plugin setting | arm | recorded / run show | fixed |
|---|---|---|---|
| Subagents, Agents can run commands, Teammates | `agent.sub_agents` (refused when on) | yes | before |
| Document Reader and its options | none: off by default in both | - | **open**: needs the reader's programs in the lane image |
| Pipelines | none: off by default in both | - | **open** |
| Strong coding nudges | `guards.strong_nudges` | yes | before |
| Cut runaway tool calls | `guards.tool_intent` | yes | before |
| Auto Compact, Compaction Strategy, Keep Recent Messages, Drop the tail from compaction number | `compaction.enabled`, `.strategy`, `.keep_recent_messages`, `.force_full_from` | yes | before |
| Compaction Council, Thinking Compaction, Capped Thinking (switches) | `compaction.council`, `.thinking_summary`, `.capped_thinking` | yes | before |
| Compaction Prompt, Full Compaction Prompt, Thinking Compaction Prompt, Council Writer/Reviewer/Synthesizer Prompt, Capped Thinking Prompt | `compaction.summary_prompt`, `.full_summary_prompt`, `.thinking_summary_prompt`, `.council_writer_prompt`, `.council_critic_prompt`, `.council_synthesizer_prompt`, `.capped_thinking_prompt` | yes | D164 |
| A prompt template's `# compaction: <id>` sections | taken from the template the session is given, before the arm's prompts, as the extension does | the template in `prompt template` | D164 (no built-in template has one) |
| Agents model | none (sub-agents are refused) | - | before |
| Check Edited Files | `guards.edit_verification` | yes | before |
| Tool Results: JSON or Text | `agent.tool_result_format` | yes | D164 |
| Change Protocol (Off, On, Static), Changes per attempt, Attempts per task | `protocol.mode`, `.max_changes`, `.max_transactions` | yes | before |
| Change Protocol: check command and expected output (Static), the model proposes the check, proposals, rethink | none | - | **open**: the proposed check is put to a person to approve; a run has none (a scripted user could) |
| Checkpoints | `agent.checkpoints` | yes | before |
| Prompt Templates | `[agent.prompt_template]` | yes / `prompt template` | before (D155, D157) |
| Web Search | none: a provider's own tool, offered only where the provider has one, on in both | - | no local provider has it |
| Hooks, MCP Display Mode, Background Edit, Feature Tips, Worktrees, Browser page size, QA Credentials, Translate Compaction Prompts | none: the editor's own | - | not part of a run |

## Library, Memory, Terminal, General

| plugin setting | arm | recorded / run show | fixed |
|---|---|---|---|
| Library (all of it), Memory (all of it) | none: off by default in both | - | **open**: the editor's retrieval |
| Terminal Execution Mode, shell integration timeout, terminal reuse, maximum terminals, default terminal profile | none: a run's commands go through the SDK's run_commands in the lane container, where the plugin uses the editor's terminal tool (040 §6.1) | - | a recorded difference |
| Preferred Language | `agent.language` (the plugin's keys; English adds nothing) | yes; the system prompt's sha256 in the `prepared` note | D164 |
| Save model requests | `run start -capture-requests` (D104) | yes | before |
| Check for Updates, Message history, Show request timings, cloud usage | none: the editor's own | - | not part of a run |
