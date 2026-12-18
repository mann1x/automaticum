# Cerebrum

> OpenWolf's learning memory. Updated automatically as the AI learns from interactions.
> Do not edit manually unless correcting an error.
> Last updated: 2026-11-08

## User Preferences
- 2026-11-12 (owner: "measuring is not going to change anything. what do you measure? a 0.5b model? or a 120b model?"): do not offer to derive a default from stored data when the quantity varies with model size or hardware; a default must be safe across all of them, and edge cases are set by hand through the override. model_reloaded.min_load_seconds stays 1 s.

- 2026-11-09, the owner: keep .wolf/memory.md to useful actions only. Do not append a row for a status tick that changed nothing ("no mail, nothing to do"); log a tick only when it acted (a deploy, a mail answered, a failure found).
- 2026-11-09, the owner: a daemon must take every configuration change live, handle signals fully, and never stop unless it truly cannot ("do I have to specify even the most basic things?"). Build the operational basics a long-running service needs without being told: live reload (SIGHUP, an API verb, a directory watch), validation before swap, graceful drain, fault isolation, clear status of what is pending a restart.
- Only the owner turns an **Open** item into a decision. Carry a recommendation and ask in batches. Never quietly bend a decision to fit an import: record it and open an O item.
- Do the owner's setup steps in the order listed. GitHub repos go under `mann1x`.
- Public repo: neutral host names only, with no nicknames, private paths or addresses. The mapping is in docs/local/hosts.local.md (untracked).
- Data never goes on the dev NVMe or the old harness's spool NVMe. Use the disk named in docs/local.
- C# is a main language, so dotnet leads the language layers.
- Write durations as "8m 13s" or "1h 02m 05s", never bare seconds.
- Every run and report starts with model (family, variant), GPU, host, inference point and sampler.
- Fix forward and label each number's method.
- Arm, sampler, guard and threshold values come from the owner. They are arm config: never hard-coded and never baked into an image. Show them before the first run. "128k" means 131072.
- (2026-10-29) This session only develops automaticum. Client sessions write their own arms, models, endpoints and lanes in their configuration directory (D118) and start their own batches.
- Every spec requirement is either built, marked "not built" with its milestone, or dropped by a decision. Re-audit with docs/audit/ after each milestone. A noticed gap is a design flaw: name it and fix it.
- Ship ready-made waiters (`automaticum wait ...`, `--each`, `--next --seen N`). Never make a client write its own polling loop.

- 2026-11-09, the owner ("add -arm-name too, of course, I mean, it's not obvious it's needed?"): when a selector has a known blind spot, close it in the same change, without asking. If an identity-by-content filter (arm id) can match another arm, a by-name filter is part of the job. Don't end a report by offering obvious completions; do them.

## Key Learnings
- Bundle check between SDK releases: compare dist files after replacing the version string, then diff only the changed .js files split at `;{}` with difflib on the token lists; a character-level SequenceMatcher on minified bundles runs for many minutes. Each release also changes core's embedded package.json, its `sdk-v1-<hash>` build key and build timestamp; those are not code changes.
- An SDK loop-guard change that changes when a verdict reaches the model (not when it is formed) is replayed by keeping every firing and marking `Given`: the views stay comparable across releases and the severity follows what the model was told. Read the diff of runtime/safety/loop-detection.ts and the orchestrator's afterTool between release tags in the cline checkout (read-only).
- 2026-11-12: a client that sends `textDocument/diagnostic` must also advertise `capabilities.textDocument.diagnostic`: servers built on vscode-languageserver (the HTML server) refuse the pull otherwise, and a host that then records an empty settled list makes check_file say clean before the push arrives (bug-097). When the runner has two paths for one tool (the SDK's halves on 4.100.277+, its ports before, `runner/host.mjs`), run the same probe on both builds in the image and diff what the model reads.
- 2026-11-12: Dependabot alerts on mann1x/automaticum are almost all in `runner/sdk/<ver>/package-lock.json` (the SDK's own dependencies: simple-git via @cerebriline/core, dify-ai-provider's nested undici/busboy, zod). Never bump them in our lockfile (it would change the SDK build and its bundle_sha256): ask the SDK owner session for a release, pin it, and dismiss older pins' alerts as tolerable_risk. `tasks/tbench2/*/oracle/requirements.txt` is the pinned scorer (never edited); `images/lsp` alerts come from bash-language-server's exact pins (zod 3.25.76, editorconfig 3.0.2). Fetch with `gh api --paginate --jq '.[] | [...] | @tsv'`, never by splitting concatenated pages.

- 2026-11-12: the SDK's CLI and extension drivers differ (browser: headless true vs "shell", 15 s vs 7 s, extra request-failure lines); for plugin parity port the extension's (BrowserSession, renderWithChrome), never the CLI's. Code the SDK inlines by Function.toString() breaks under minification (transform_image's planTransform, bug-096): test SDK page builders by running their built output.

- 2026-11-12 (D149): VS Code parity of ask_lsp/check_file needs the extension's halves, not core's: core's createCheckFileTool is a syntax check with another description; the extension's (apps/vscode/src/sdk/check-file-tool.ts) reads LSP diagnostics. Core replaces its check_file/list_files by name when a host passes its own in extraTools. Core reads `regressed` on a tool result (loop tracker), so diagnostics after edits change guard behaviour.
- 2026-11-12: language servers need every server request answered with an object (null crashes the CSS validator and the HTML page validation with it); the HTML server (vscode-langservers-extracted 4.10.0) needs js/ts.implicitProjectConfig and TypeScript libs at node_modules/node_modules/typescript; csharp-ls is pull-only; rust-analyzer's type errors come from cargo check on didSave and need a uid-1000-writable workspace.
- Detector thresholds (D148): the package constant stays the registry default (single source); a function reads locals from `o.T`/`v Values` at its top (`x := o.T.Int(ThX)`) so its body is unchanged; a constant used as an array size becomes `make([]int, n+1)`; a count used as a divisor gets `Min: 1`. New detector code must read thresholds this way, never the constant directly.
- A threshold ported from a client script is checked against that script's own code: score the cases with the script verbatim (Python) into testdata and compare (internal/detect/testdata/block_repeats.json).

- Go harness for coding agents on @cerebriline/sdk. The truth is docs/specs plus decisions.md. archive/ is input only and the old harness is READ-ONLY. During a batch: no lane image or bin/ rebuild and no daemon restart.
- Host GCC 10 can't link DuckDB, so packages that import `internal/store/duck` use `make build`. A store command goes in `store_cgo.go` with a stub in `store_nocgo.go`. The old corpus has private strings (never quote it) and streams of up to 5 GB, so corpus walks are daemon jobs.
- Config: `template = true` arms are extend-only. Use `parse()`, because Go `flag` stops at the first positional. Drop a field from Resolved() if a false value must not change the arm's identity. Decode JSON into a fresh value, because encoding/json merges keys into an existing map.
- Runs: a run row needs a verdict. In-flight runs live in `lane_state`. Verdict rules live only in `run.Decide`. A new `store.State` method must also go into the fakes in the daemon and run tests. `run.Fault` (ported from llms `Kr`): the SDK already retries infrastructure errors, so a run that ends on one is ABORTED unless the oracle passed.
- Daemon: the regression view is `compareView(split="build")`. `pool` excludes runs on an older task version unless pooled. Mutating calls carry `Automaticum-Client`.
- Ingest: add new detectors to `owned`, and bump `AnalysisVersion` when `Versions` changes. `ingest.Load`+`Derive` is the analysis without writes, so reuse it for read-only reruns. Error classes already exist (`ErrorClass`): never write a second classifier.
- Event stream: a turn cut by the output or wall limit has no `content_end` (`Block.Unfinished`; it ends at its last delta). Its retry exists only in the wire (`WireAnswers`, bug-076/077). A cut tool call has input "{}", and its arguments exist only in the wire's `Request.Calls`. A run in flight has no wire capture yet.
- To set a threshold from data, use the learned-detector-measurement skill: a throwaway `go test -c` binary run read-only on the lane host and deleted afterwards.
- Docker:
  - `/changes` lists mount points, so filter them (`docker.notMounts`).
  - A tmpfs takes its target's owner and mode, so oracle `writable` paths use `exec,mode=1777`.
  - CapDrop ALL blocks a root chroot, so `run_as="root"` adds the default caps.
  - Local images have no repo digest, so an imported suite's oracle uses the source image's digest.
  - Lane layers `COPY --from` the oracle image's digest: check its Debian release first (bug-032).
  - Use MinAPIVersion and never pin one API version (bug-027).
- SDK: it is the owner's fork, the cline monorepo beside this one. Fix it on `main` with a Vitest and release it per `docs/protocols/BUILD-RELEASE-DEPLOY.md`. Releasing is outward-facing, so ask the owner first. Then pin it with learned-new-sdk-release and check that the ported guard code is unchanged (`git diff --stat v<old> v<new> -- sdk/packages`).
- SDK behaviour:
  - A run ends on the second text-only reply.
  - The SDK spawns `rg` and `git`.
  - The reasoning guard ends a run after `maxConsecutiveTrips` unless the host answers `continue`.
  - The struggle detector is attached only when escalation tools or spawn_agent exist.
  - Grep the bundle for `kind:"..."` before claiming the SDK sends no event for something.
  - Use notices and never match guard sentences.
- SDK builds live in `runner/sdk/<build>/`, with the lockfile from the Node 22 container. Bundles are mounted read-only. `Run.Harness` holds only the release confirmed at run time.
- Wire: a settings read-back proves nothing; check the first `/api/chat` request carrying `tools`. On OpenAI-compatible endpoints the arm owns thinking. opencoti and xollama servers get that SDK provider. Check `Request.OpenAI` before expecting `options.*` (bug-019).
- Export spans count code points, while guard `verdict.chars` counts UTF-16 units.
- Runner: a new file goes on the COPY line of images/base/Dockerfile. Regenerate `runner/test/arm-stub.json` after changing stub.toml or base.toml. Run tests with `--network none`.
- Gates: run `oracle verify` per task hash on each installation (bug-038). `internal/gate` imports `internal/run`, never the reverse.
- Human-read output goes through `internal/human`; `--json` stays raw. Use `fail()`, because `do()` drops error bodies.
- llama-server: `/props` is at the root and `n_ctx` is per slot. On a new server, check chat_format and reasoning_format.
- Verify an audit gap against the code before building it. A batch id is not its runs' prefix: read `batch` from `run show -json`.

## Do-Not-Repeat
- 2026-12-04: in Go tests, decode each JSON answer into a fresh struct: fields left out by omitempty keep the previous decode's values (a released run still read Held:true).
- 2026-11-20: run make test (not only oracle verify) before committing a task version change: internal/task/task_test.go pins manic_miner version and fixture count (bug-098).
- 2026-11-20: validatePromptTemplate with a session's knownToolNames flags ~44 unknown-tool sections on every builtin (they cover all 57 SDK tools); check the rendered template without tool names and compare request.tools to rendered.tools instead.
- 2026-11-12: a JSON field that may be "not asked" must never share its encoding with "empty": no omitempty on an opt-in block, and the header says what was included (bug-094: clients read a missing metrics block as zeros).

- 2026-11-12 (owner: "why v4 and v5 should not be comparable? don't be silly"): a task version bump is not automatically a comparability boundary. Ask what the measurement is: if the verdict is unchanged, or a stored workspace can be scored by the new oracle (rescore), the versions are comparable. Never copy a client's "boundary" wording without checking it against the verdict pattern.

- 2026-11-12: OpenWolf's session consolidation can replace real .wolf/memory.md rows with `> Consolidated session (0 actions)` lines. Before committing, diff memory.md against HEAD; rebuild from HEAD plus the new rows if rows vanished.

- 2026-11-12: an oracle the agent runs must never print a top-level success beside a failing part: the agent reads the first `ok`. Fold every check into the headline field and keep any older meaning under its own name (bug-090).

- 2026-11-09: a filter or list must cover runs in every state, queued and running included, or say loudly what it leaves out. A run not finished still has an arm (the one it started with, or would start with now). Every noun the harness runs needs a way to see what is active (`arm ls --active`, `run ls --state`): ask "can a person and an assistant see what is running right now, by this noun?" before calling a command done (bug-088).

- 2026-11-09: never capture a config object's maps for direct reads in a long-running process. Read through locked accessors and swap whole after validating (config.Local.Reload/Apply); a run in flight keeps the value it took. Take signal handlers at the first moment of start-up (a default SIGHUP kills the process), ignore SIGPIPE, and let the CLI reach the daemon from automaticum.toml alone (config.LoadClient), never a full LoadLocal.

- 2026-11-08: anything that compares SDK releases must read a local build's version (`4.100.275+<commit>` in an arm, `4.100.275-g<commit>` as the package and run record version): use detect's releaseAtLeast, never split on '.' and Atoi. When an SDK release changes a guard automaticum replays (loop-detection.ts, reasoning guards), add a release-gated rule set (`CallGuardFor`, `RulesFor`) and bump detect.Version; diff the guard file between release tags before adopting a release.

- 2026-11-08: a tool hint that names an edit or a verdict must be proved by the authority it names (the parser, the oracle), never by a heuristic of its own. Its tests must use real code that passes that authority after the fix. The SDK's delimiter scan called a bracket-count edit 'checked' and deleted a correct } on the manic_miner seed (bug-082); its fixtures never parsed. vitest runs under Node and the CLI under Bun: test runtime-dependent code on both.
- 2026-11-07: in a stub smoke test, `run start` prints the batch id first. Take the run id with an anchored `grep -oE '^[0-9]{8}-[0-9]{6}-[0-9a-f]{6}'`, check the stub's `/api/version` first, and stop the stub only after `wait run` returns 0.
- 2026-11-05: never chain `git push` after the `git show HEAD` gate. Run the gate, read it, then push in a separate call.
- 2026-11-04: before telling a client a config key, read `examples/config/automaticum.toml`. Its keys are top-level; there is no `[daemon]` table (bug-080).
- 2026-11-02: when deploying to a lane host, copy binaries to `bin/<name>.new` and `mv` them after the idle check. Never scp into `bin/`.
- 2026-10-29: the private-string gate fails closed:
  - Use NUL-separated names and accept only grep exits 0, 1 or 123.
  - Never chain the commit with `;` and never write patterns to tracked files.
  - Read false positives.
  - Caliber rewrites files after the staged gate, so rerun the gate over `git show HEAD` before pushing.
- 2026-10-25: "must declare" means a config declaration, not a heuristic. Grow the tool; never drop tasks.
- 2026-10-25: in hand-written TOML, put top-level keys before the first table. Don't rewrite catalogue family or size from a model description: use `notes` and ask.
- 2026-10-25: rebuild the base on a host before a stub run on a new layer (bug-041). Never pkill or pgrep a pattern that appears in the same command.
- 2026-10-13: never invent detector, guard or limit numbers. xollama's GPU host is `windows-2`. Job waiters need an exit-code file, a failure exit and a time bound.

## Decision Log
- 2026-11-14 D153: SDK 4.100.282 is the arm template's default (owner "chk mail" on the SDK owner's "integrate it as you did .277"). Its loop guard gives a verdict only when the call fails or a write lands on the same answer again: replayed as CallGuard282 (library 10, analysis 23), firings keep being reported with `given`; repeated_tool_call restarts after a success (RepeatedCallsFor).
- 2026-11-15 D154: SDK 4.100.283 is the arm template's default (owner "chk mail" on the SDK owner's "pin and integrate it as you did .282"). It is 4.100.282 with the two dependency advisories cleared (OTel core 2.12, provider-utils 5.0.0 gone); agents, shared and llms byte-identical, core only the OTel 2.x log processor constructor, so CallGuard282 and library 10 hold, no detect.Version bump.
- 2026-11-19 D155: [agent.prompt_template] use = auto (default: SDK resolveSessionPromptTemplate, family from /api/show on ollama/xollama), default, <name>, or custom + file (text in the resolved arm). auto on ollama/xollama changes arm identity (protocol 12); other providers keep it. Forced templates go through shared.renderPromptTemplate over default.md with a provider claim.
- 2026-11-20 D156: default SDK release 4.100.288 in the repo's base.toml (owner: "integrate the new cerebriline sdk"). The blackswan-2 host base.toml is the installation's: 38 of its 65 arms follow it, so it is not moved without the client's go.
- 2026-11-20 D157: every run reports its prompt template (finding prompt_template, run show line) and the SDK's validatePromptTemplate on the rendered template plus tools no section covers (prompt_template_incomplete, prompt_template.* metrics, analysis 24, protocol 13); [agent.prompt_template] disabled (auto only, never default) always passed as disabledTemplateNames so the container's settings file never decides. Owner: "we missed the prompt template integration so far, big mistake".
- 2026-11-21 D158: held-out task runs (manic_miner, tbench2) may be exported for anti-loop training, loop-onset only (owner via backup_models: "it's not a problem to train for anti looping with manic miner, we are not giving up solutions to an eval"; confirmed here "Loop-onset only"). `export conversations --anti-loop` / `?anti_loop=1`: requests up to the first loop span's turn, that response cut in its stream at the span start, run record without oracle output (verdict reason, findings, metrics, blobs, provenance); dir marked ANTI_LOOP_ONLY, never mixed with a training export; CLI stops if the daemon returns a run without use=anti_loop (pre-D158 daemon would hand out the whole run). A relayed owner quote that reverses a decision is confirmed with the owner in session before building.
- 2026-11-21 D159: batch seed list (owner: "2 arms with 10 runs with each a list of 10 seeds? so each pair is tested with the same seed?"; then "build the seed list feature"). `run start --seeds 1-10` / StartRequest.Seeds: round k of every arm×task gets seed k; ctl.Seeds by run id (retry copies); run.Request.Seed -> Job.seed (protocol 14) -> runner sends sampling.seed whoever owns the sampler (tag owner: providerConfig.sampling {seed} alone) and reads it back; provenance.seed, RunView.Seed, run show line; arm identity unchanged, basis fact "per run, from the batch's seed list"; arm with sampler.seed refused at queue, skipped at run; compare pairs by task+seed when all runs have one (Paired.by). Told the owner: a seed pairs only the sampler draws until the texts first differ.
- 2026-12-04 D160: lane `cpuset` (owner's approval relayed by backup_models #2500: a trainer pinned to CPUs 16-31 on the lane host). config.Lane.Cpuset (ValidCpuset at load) -> docker.Spec.CpusetCpus -> HostConfig.CpusetCpus on the run container; oracles get it through ctx (`task.WithCpuset`, read in RunOracle) from run.go's octx and from the rescore goroutine (the run's lane), so RunOracle's signature is unchanged; provenance container.cpuset, RunView.Cpuset, run show / lane show / lane ls. Not in arm identity or basis.
- 2026-11-12 D152: SDK 4.100.277 is the arm template's default (owner: "mail ollama to fix the sdk bugs and release a new one, then integrate it", read as D142/D143's "integrate"). It releases X15: the runner uses the SDK's createLspHost, createDiagnosticsCheckFileTool, createEditorDiagnosticsHooks, createChromeBrowserDriver, createChromeRenderDriver when the build exports them (runner/host.mjs), its own ports on older builds; prepared note `source`. No protocol bump (job and last line unchanged).

- 2026-11-12 D151: Library tools and semantic search are not emulated for now (owner: "we don't need the library tools and the semantic search now"). Do not propose them as next work until the owner asks.

- 2026-11-12 D150: the browser with Chrome in the lane, `[agent.browser]` (browser, render_image, transform_image on the extension's drivers; Chrome for Testing 131 at puppeteer-core 23.11.1's revision, under /opt/automaticum/browser). Owner: "add the browser too, with chrome in the lane". SDK fixes asked as X15 (owner: "mail ollama to fix the sdk bugs and release a new one, then integrate it").

- 2026-11-12 D149: the editor's language servers emulated for every lane language as `[agent.lsp]` (enabled, diagnostics_after_edits); off/absent keeps arm identity; one tool removed with disabled_tools; protocol 11. Owner: "we need search_codebase and ask_lsp to work in automaticum", "complete support of lsp, not only .ts".
- 2026-11-12 (D148): model_reloaded.min_load_seconds = 1 s is the owner's ("keep 1 second ... there's no safe default value which is better than 1 second"); origin owner, no harness origin remains.

- 2026-11-12 (D148): every detector/measure threshold: default from the SDK where it has the rule, else the owner (source recorded); overridable per installation ([thresholds] in automaticum.toml) and per detect read (--threshold); every read records effective value + from (sdk/owner default, config, cli). Loop blocks: block max_repeat >= 20 (owner; SDK has no per-block repeat rule), unit rules ported from the client's loopscan and proven equal on 43 blocks. Not per arm: guards that change the run already live in the arm.
- 2026-11-12 (D147): `detect --json` carries every metric by default (owner: "mail automaticum to add the metrics"); `--metric` narrows, `--metric none` opts out; header `metrics_included`; row `metrics` null only when not asked; totals `loops` = reasoning_loop cuts per model hour. Thresholded loop measures (maxrep>=20, thinking share in loop blocks) left out until a threshold is given.
- 2026-11-12 (D146): a server already running is one automated step (owner: "it must read all the aliases, it's ridiculously complex to start a new arm ... including asking the idempotency key"). Probe takes id, aliases or /props model_alias; endpoint `forward_to` (daemon forwards a loopback-only server, no socat); run start preflights the endpoint before queueing (`--no-preflight`); `automaticum run server` writes/reuses endpoint + arm (server sampler by default, sampler.owner = "tag"), attaches an idle lane, proposes the key, reloads, starts.
- 2026-11-12 (D145): manic_miner task version 5: the oracle's top-level `ok` is runs AND game_logic.ok; the old meaning is `runs`. v4 and v5 are comparable (owner); a run rescored by a later version's oracle is compared at that version (compare/report ab/basis show).

- 2026-11-09 (D144): the running daemon takes a changed configuration without a restart (SIGHUP, `config reload`, the `watch_config` watcher); refused whole on any problem; lanes, endpoints, settings, token, listen live; data_root/archive_root/docker_socket/repo from the next start, named; removed lanes finish their run; queued runs without lane/endpoint wait; panics end one run, not the daemon.

- 2026-11-08 (D143): the arm template's default SDK release is 4.100.276 (owner: "integrate .276 when ready", read as D142's "integrate" = harness default + host). Arms that state their own release keep it.

The full list is in docs/specs/decisions.md; keep this log in step with it.

- D1-D101 (10-12 to 10-23): Go on hosts, Node in lanes; Docker and TOML; DuckDB, Lance and blobs; automaticum never launches model servers.
- D102-D117: export of conversations, request capture, the public training pool, batch limits, `stop_on`, tbench2 held out, the runner under /opt/automaticum, held-out batches, export spans.
- 2026-10-29 D118: arms and models live in `<config>/arms` and `<config>/models`; the repo ships examples only.
- 2026-11-01 D119: a drain releases a held run. D120-D125: cohorts, rescore, `requires`, `busy_command`, `quarantine_after`, priority and reserve. D126-D129: struggle signals, edit without a check, turn pathologies, the ported call guard.
- 2026-11-02 D130: the baseline is the campaign's or cohort's baseline arm, else the parent arm. D131: swallowed_argument. D132: tokens are stored hashed.
- 2026-11-03 D133: `detect` over any set of runs. D134: duplicate_definitions (more than 3, from data). D135: the repetition guard, an observe-only detector with an arm opt-in to stop. D136: on a held stream the oracle decides.
- 2026-11-04 D137: private training tasks can be exported. D138: the idle limit counts arriving bytes. D139: per-request first byte and endpoint meta. D140: `task pin`. D141: `config check`.
- 2026-11-05 D142: the default SDK release is 4.100.274.
- 2026-12-04 D161: legacy task version 4 = build.txt oracle_version v6, from run 20261120-110845-0433 (owner: "add task version 4"); importer 0.3.0; sibling lanes placed by their own build file (oracleGeneration).
- 2026-12-04 D162: `endpoint pause|resume` with per-endpoint [on_pause]/[on_resume] hooks (command/script argv, or url request; timeout_s 600, ready_timeout_s 1800 defaults). Hook only after every run is held; resume waits until the server serves the runs' models. Nothing releases a run on a paused endpoint; a daemon drain resumes a hooked paused endpoint first, else waits. Owner: hooks are set at endpoint setup, "a hook doesn't mean a library, management, orchestration".
- 2026-12-04 D163: hold observable (run ls held/pausing, JSON held/held_since/pausing, state stays running), run|lane|batch pause --wait (exit 4 timeout, run pause 5 if ended), abort prints time lost, reason `operator abort: <t> of work lost`; 050 §4 recipe + D77 superseded. Cause: a client aborted 35 runs at GPU handoffs instead of pausing.
- 2026-12-11 D164: thinking.budget_message (arm owns thinking, on): runner sends sampling.thinkBudgetMessage (reasoning_budget_message on llamacpp/opencoti, think_budget_message on Ollama) AND compaction.cappedThinkingBudgetMessage, because storedProviderSettings "ignore" means the SDK never reads the plugin's stored sampling (Knt returns undefined). Protocol 15, wire_arm 4, analysis 25 with finding thinking_resolved (run show "thinking budget", "prior reasoning"). Effort->tokens is the SDK's (Of: max 4/5, high 1/2, medium 1/4, low 1/8, minimal 1/16 of the output cap), never ours. Owner via backup_models, then "go on".
- 2026-12-11 D164 (part 2): the plugin's other session settings became arm fields (thinking.level = the plugin's "Reasoning effort", not effort; model.request_timeout_s Ollama/xOllama only; sampler.num_keep/num_gpu; agent.tool_result_format, read_limit (0 = off), language (the plugin's 18 keys, "Speak in <key>."), [agent.notices] opencoti/xOllama; 7 compaction prompts, a template's `# compaction:` section first). Table: docs/audit/2026-12-11-plugin-settings.md; the rest is O41. At defaults runs match the plugin (read limit 24000, tool results text).
- 2026-12-13 D165: an arm's own output cap (model.output_tokens > 0) or thinking.budget_tokens is allowed but flagged: OVERRIDE lines first in run show, compare/report batch per arm, run start warnings (owner chose 'allow but flag loudly' over refuse/forbid). Default = SDK's rule, as the plugin. Origin: a client layer on blackswan-2 stated 32000 believing it was the plugin's.
- 2026-12-18 D166: blobs longer than one chunk stored deduplicated (FastCDC ~1 MiB chunks, once per tier under chunks/, blob file = chunk list, format v2); blob sha256 unchanged so no reference moves. Owner chose: convert existing blobs in the daemon background (read back to hash first, mtime kept); archive tier self-contained and deduplicated within itself; zstd -d no longer reads v2 files, `store cat` does; replaces D47's storage part. Origin: blackswan-2 store at 197 GiB, mostly workspace tars repeating the 143 MB task test runner; measured 14.7% of stored bytes on 640 blobs.