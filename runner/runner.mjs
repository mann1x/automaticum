#!/usr/bin/env node
// The runner: one agent session for one run, inside the lane's container.
//
//   node runner.mjs /job/job.json
//
// It reads the job, checks that the SDK installed is the release the job
// names, starts a session built from the resolved arm and nothing else,
// compares what the SDK says it built with the arm, and prints everything
// as JSON lines. It never runs the oracle and never sees it.
// The contract is in PROTOCOL.md.

import { execFileSync } from "node:child_process";
import { createHash } from "node:crypto";
import { existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, statSync, writeSync } from "node:fs";
import { mkdir, writeFile as writeFileAsync } from "node:fs/promises";
import { tmpdir } from "node:os";
import { basename, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { BUNDLED_SKILLS_ON_BY_DEFAULT, buildConfig, compareResolved, derivedFromArm, languagePrompt, runSeed, unsupported } from "./session.mjs";
import { ACT_MODE_CONTINUATION_PROMPT, createSwitchToActModeTool, withSwitchTool } from "./plan.mjs";
import { guardTrip, limitBreach, reasoningLimitAnswer, stopsOn } from "./guards.mjs";
import { chromePath, mermaidPath } from "./browser.mjs";
import { buildBrowserDrivers, buildLsp } from "./host.mjs";
import { checkTemplate, describeTemplate, resolveTemplate, TemplateError, toolCoverage } from "./template.mjs";
import { privateTools } from "./tools.mjs";
import { createUser } from "./user.mjs";
import { createWire, describe } from "./wire.mjs";

const PROTOCOL = 15;
const SDK_PACKAGE = "@cerebriline/sdk";
const EXIT = { completed: 0, error: 1, refused: 3, invalid: 4, wall_limit: 5, guard_stop: 6 };

// An Error inside an event serialises to {} unless it is described.
const plain = (_key, value) => (value instanceof Error ? describe(value) : typeof value === "bigint" ? String(value) : value);

// Lines are written synchronously: a line is whole or absent, and nothing is
// lost when the process is ended right after its last line.
function out(kind, fields) {
	writeSync(1, JSON.stringify({ t: new Date().toISOString(), k: kind, ...fields }, plain) + "\n");
}
const note = (what, fields = {}) => out("runner", { note: what, ...fields });

function end(outcome, fields = {}) {
	out("end", { outcome, ...fields });
	process.exit(EXIT[outcome] ?? 1);
}

// installedSDK finds the package on disk and reads its release from its own
// manifest. The SDK's build constant carries another number.
function installedSDK() {
	let dir = dirname(fileURLToPath(import.meta.resolve(SDK_PACKAGE)));
	for (;;) {
		try {
			const manifest = JSON.parse(readFileSync(join(dir, "package.json"), "utf8"));
			if (manifest.name === SDK_PACKAGE) return { dir, release: manifest.version };
		} catch {}
		const up = dirname(dir);
		if (up === dir) throw new Error(`${SDK_PACKAGE} has no manifest on disk`);
		dir = up;
	}
}

// packageHash is the sha256 over the name and hash of every file of the
// installed package, in name order.
function packageHash(dir) {
	const files = [];
	const walk = (d) => {
		for (const name of readdirSync(d).sort()) {
			if (name === "node_modules") continue;
			const p = join(d, name);
			const st = statSync(p);
			if (st.isDirectory()) walk(p);
			else if (st.isFile()) files.push(p);
		}
	};
	walk(dir);
	const all = createHash("sha256");
	for (const f of files) all.update(f.slice(dir.length) + "\0" + createHash("sha256").update(readFileSync(f)).digest("hex") + "\n");
	return all.digest("hex");
}

async function main() {
	const job = JSON.parse(readFileSync(process.argv[2], "utf8"));
	const arm = job.arm;
	const sdkFound = { release: "", package_sha256: "" };
	if (job.protocol !== PROTOCOL) end("refused", { reason: `the job speaks protocol ${job.protocol}, this runner ${PROTOCOL}`, sdk: sdkFound });

	// 1. The SDK release, before anything else.
	let pkg;
	try {
		pkg = installedSDK();
		sdkFound.release = pkg.release;
		sdkFound.package_sha256 = packageHash(pkg.dir);
	} catch (err) {
		end("refused", { reason: "the SDK release cannot be established: " + describe(err).message, sdk: sdkFound });
	}
	if (sdkFound.release !== job.sdk_release) {
		end("refused", { reason: `the installed SDK is release ${sdkFound.release}, the arm names ${job.sdk_release}`, sdk: sdkFound });
	}
	const cannot = unsupported(arm);
	if (cannot.length > 0) end("refused", { reason: "the arm asks for what this runner cannot do", problems: cannot, sdk: sdkFound });

	// 2. A clean place: a home nobody wrote to, a data directory that is
	// collected afterwards, and no setting carried in by the environment.
	for (const key of Object.keys(process.env)) {
		if (/^(CLINE|CEREBRILINE|OLLAMA|XOLLAMA)_/.test(key)) delete process.env[key];
	}
	const home = mkdtempSync(join(tmpdir(), "home-"));
	process.env.HOME = home;
	process.env.USERPROFILE = home;
	const dataDir = join(job.out, "data");
	mkdirSync(dataDir, { recursive: true });

	// Bytes arriving on a model response are activity: the note keeps the
	// harness's idle clock from running while a slow request is alive
	// (protocol 10, D138), at most every 10 s, the cadence the harness reads
	// the endpoint's /slots at.
	const wire = createWire({ file: join(job.out, "wire.jsonl"), onActivity: (a) => note("receiving", a) });
	// The runner's own tools, off the agent's PATH (D113), found by the SDK
	// that is imported next.
	const tools = privateTools(join(dirname(fileURLToPath(import.meta.url)), "..", "bin"));
	const sdk = await import(SDK_PACKAGE);
	// The scripted user (040 §6.2). Its actions need the session, which is
	// made below; they are only ever taken once it runs.
	let core;
	const user = createUser(job, {
		out,
		act: async (rule) => {
			const failed = (err) => note("user_action_failed", { rule: rule.index, do: rule.do, error: describe(err) });
			switch (rule.do) {
				case "steer":
				case "queue":
					// Not awaited: a queued message waits for the turn to end.
					core.send({ sessionId: session.id, prompt: rule.text, delivery: rule.do }).catch(failed);
					return;
				case "cancel":
				case "mode":
					// A switch is made once the running work has stopped.
					await core.abort(session.id, "the scripted user " + (rule.do === "mode" ? "switches mode" : "cancelled")).catch(failed);
					return;
				case "restore":
					if (rule.restore !== "workspace") {
						// A fork is made once the running work has stopped.
						await core.abort(session.id, "the scripted user restores a checkpoint").catch(failed);
						return;
					}
					try {
						const res = await core.restore({ sessionId: session.id, checkpointRunCount: rule.checkpoint, restore: { messages: false, workspace: true } });
						note("restored", { rule: rule.index, checkpoint: res?.checkpoint ?? null });
					} catch (err) {
						failed(err);
					}
					return;
			}
		},
	});
	// Every model request and response as the SDK sent and read them,
	// when the batch asks (D104; SDK 4.100.261 on): one file each under
	// requests/, kept by the harness as the model_requests blob.
	const capture = job.save_model_requests ? { dir: join(job.out, "requests"), responses: true } : undefined;
	if (capture) note("capture", { dir: capture.dir });
	core = await sdk.ClineCore.create({
		backendMode: "local",
		dataDir,
		...(capture ? { saveModelRequests: capture } : {}),
		clientName: "automaticum-runner",
		fetch: wire.fetch,
		capabilities: {
			// One record of the files read, for every session of the run, as
			// the extension keeps one for its controller's lifetime: the
			// read-before-edit guard does not forget across a mode switch or
			// a fork (Cerebriline session, 2026-10-15). Without it core
			// makes a fresh one per session.
			readReceipts: sdk.createReadReceipts(),
			requestToolApproval: (request) => user.approval(request),
			toolExecutors: {
				askQuestion: async (question, options) => user.question(question, options),
			},
		},
	});

	// 3. Bundled skills the arm does not list are switched off. This writes
	// the global settings file, which is therefore the runner's own.
	const switchedOff = BUNDLED_SKILLS_ON_BY_DEFAULT.filter((s) => !(arm.agent.bundled_skills ?? []).includes(s));
	for (const skill of switchedOff) sdk.setBundledSkillEnabled(skill, false);

	// 4. The system prompt, built as the hosts build it, with the IDE name
	// the arm states, on the template the arm chooses (040 §6.1.4, D155):
	// "auto" asks an Ollama or xOllama server for the model's family, as
	// the extension does, through the wire so the request is recorded.
	let template;
	const shared = await import("@cerebriline/shared");
	try {
		template = await resolveTemplate({
			sdk,
			shared,
			arm,
			baseUrl: job.endpoint.base_url,
			fetch: wire.fetch,
			globalDir: join(dataDir, "templates"),
			workspaceDir: join(job.workspace, ".clinerules", "templates"),
		});
	} catch (err) {
		if (!(err instanceof TemplateError)) throw err;
		end("refused", { reason: err.message, sdk: sdkFound });
	}
	note("prompt_template", {
		message: sdk.describeResolvedPromptTemplate?.({ modelId: arm.model.model, family: template.family }, template.rendered),
		...describeTemplate(template, arm),
	});
	const promptFor = (mode) =>
		sdk.getClineDefaultSystemPrompt({
			ide: arm.agent.host_ide,
			workspaceRoot: job.workspace,
			workspaceName: basename(job.workspace),
			mode,
			providerId: arm.model.provider,
			platform: process.platform,
			basePrompt: template.rendered?.system,
		});
	const sha = (text) => createHash("sha256").update(text).digest("hex");
	const hooks = sdk.createPromptTemplateHooks({ rendered: template.rendered, ideName: arm.agent.host_ide, log: (m) => note("prompt_template", { message: m }) });
	// The template's check (D157): the SDK's validator on what the session
	// is given, and the tools no section describes, once they are known.
	const templateCheck = checkTemplate({ shared, template });
	const coverage = toolCoverage({ rendered: template.rendered, note });
	const firstPrompt = promptFor(arm.agent.mode);

	// 4a. The editor's language servers, for an arm with [agent.lsp]
	// (040 §6.1, D149): ask_lsp as the extension builds it, the extension's
	// check_file reading their diagnostics, and the diagnostics after
	// edits; the SDK's halves from 4.100.277, the runner's ports before
	// (host.mjs). The servers of the workspace's languages start now, as an
	// editor's do when it opens the folder; any other on its first question.
	const lspArm = arm.agent.lsp?.enabled === true ? arm.agent.lsp : null;
	const lspBuilt = lspArm
		? buildLsp({ sdk, cwd: job.workspace, note, diagnosticsAfterEdits: lspArm.diagnostics_after_edits !== false })
		: null;
	const lsp = lspBuilt?.host ?? null;
	const lspTools = lspBuilt?.tools ?? [];
	const lspHooks = lspBuilt?.hooks;
	const lspStarted = lsp ? lsp.prewarm() : [];

	// 4b. The browser, for an arm with [agent.browser] (040 §6.1.3, D150):
	// the SDK's browser, render_image and transform_image tools on the
	// extension's drivers (the SDK's from 4.100.277, the runner's ports
	// before) and the lane's Chrome. Nothing starts until the agent calls one.
	let browserTools = [];
	let browserSource = null;
	if (arm.agent.browser?.enabled === true) {
		const onError = (message, error) => note("browser_error", { message, error: describe(error).message });
		const writeImage = async (absolutePath, data) => {
			await mkdir(dirname(absolutePath), { recursive: true });
			await writeFileAsync(absolutePath, data);
		};
		const fileExists = async (absolutePath) => existsSync(absolutePath) && statSync(absolutePath).isFile();
		const drivers = buildBrowserDrivers({ sdk });
		browserSource = drivers.source;
		browserTools = [
			sdk.createBrowserTool({ cwd: job.workspace, createDriver: drivers.createDriver, onError }),
			sdk.createRenderImageTool({ cwd: job.workspace, createDriver: drivers.createRenderDriver, writeFile: writeImage, onError }),
			sdk.createTransformImageTool({ cwd: job.workspace, createDriver: drivers.createRenderDriver, fileExists, writeFile: writeImage, onError }),
		];
	}
	note("prepared", {
		sdk: sdkFound,
		node: process.version,
		private_tools: Object.keys(tools),
		bundled_skills_switched_off: switchedOff,
		prompt_template: describeTemplate(template, arm),
		prompt_template_errors: template.errors?.length ?? 0,
		prompt_template_warnings: template.warnings?.length ?? 0,
		prompt_template_check: templateCheck,
		model_family_looked_up: template.lookedUp,
		model_family: template.family ?? null,
		system_prompt_sha256: sha(languagePrompt(firstPrompt, arm.agent.language)),
		system_prompt_bytes: Buffer.byteLength(languagePrompt(firstPrompt, arm.agent.language)),
		// The run's own seed from the batch's seed list (D159), or null.
		seed: runSeed(job) ?? null,
		lsp: lsp
			? {
					tools: lspTools.map((t) => t.name),
					diagnostics_after_edits: lspHooks !== undefined,
					source: lspBuilt.source,
					started: lspStarted,
					servers: lsp.status(),
				}
			: null,
		browser:
			browserTools.length > 0
				? { tools: browserTools.map((t) => t.name), source: browserSource, chrome: chromePath() ?? null, mermaid: mermaidPath() !== undefined }
				: null,
	});

	// 5a. The hold (PROTOCOL.md): while the file "hold" stands next to the
	// job, the run waits before its next model request. The request being
	// answered has finished and its tools have run; nothing is cut. The SDK
	// awaits this hook before every request and keeps every counter and
	// guard as it is. Time held is not the run's: the wall limit stops.
	const holdFile = join(dirname(process.argv[2]), "hold");
	// The session the run talks to now. A mode switch starts it again under
	// the same id; a restore of the messages (D86) starts another.
	// switchQueued says the agent called switch_to_act_mode: the switch is
	// made once the run has ended, as the extension makes it.
	const session = { id: job.session_id, mode: arm.agent.mode, forks: 0, switchQueued: false };
	const switchTool = createSwitchToActModeTool(sdk.createTool, { currentMode: () => session.mode, queue: () => (session.switchQueued = true) });
	// A session stays open after a run of it ends when the scripted user may
	// speak again, or when the agent may switch itself to act mode.
	const interactive = user.continues || arm.agent.mode === "plan";
	let wall;
	let wallLeft = job.wall_s * 1000;
	let wallFrom = 0;
	let wallFired = false;
	const runFrom = Date.now();
	let heldMs = 0;
	const armWall = () => {
		wallFrom = Date.now();
		wall = setTimeout(() => {
			wallFired = true;
			note("wall_limit", { wall_s: job.wall_s });
			core.abort(session.id, "wall limit").catch((err) => note("abort_failed", { error: describe(err) }));
		}, wallLeft);
	};
	const beforeModel = async () => {
		if (existsSync(holdFile)) {
			clearTimeout(wall);
			wallLeft = Math.max(0, wallLeft - (Date.now() - wallFrom));
			const since = Date.now();
			note("held", { requests_so_far: wire.count() });
			let beat = since;
			while (existsSync(holdFile)) {
				await new Promise((r) => setTimeout(r, 500));
				if (Date.now() - beat >= 60000) {
					beat = Date.now();
					note("holding", { held_ms: beat - since });
				}
			}
			note("released", { held_ms: Date.now() - since });
			heldMs += Date.now() - since;
			armWall();
		}
		await user.beforeModel(Date.now() - runFrom - heldMs);
	};

	// 5. The session, from the arm alone; what the SDK built is read back
	// before the first request and a difference stops the start. A session
	// started again in another mode, or forked, is built and read back the
	// same way, for its own id and mode.
	let problems = null;
	// limitProblems are the reasoning-loop limits the SDK applied against
	// the arm (D108): each makes the run invalid.
	const limitProblems = [];
	const startInput = (id, mode) => {
		const own = { ...job, session_id: id, arm: { ...arm, agent: { ...arm.agent, mode } } };
		const built = buildConfig(own, {
			systemPrompt: mode === arm.agent.mode ? firstPrompt : promptFor(mode),
			templateCompaction: template.rendered?.compaction,
			fetch: wire.fetch,
			onConfigResolved: (resolved) => {
				note("config_resolved", { session: id, mode, resolved, derived: derivedFromArm(own, resolved) });
				const found = compareResolved(own, built.config, resolved, { wroteGlobalSettings: switchedOff.length > 0 });
				problems = [...(problems ?? []), ...found];
				if (found.length > 0) throw new Error("the session is not the arm: " + found.join("; "));
			},
			onReasoningLoopLimitReached: (context) => {
				const action = reasoningLimitAnswer(arm.guards.stop_on ?? []);
				note("guard_limit", { guard: "reasoning_loop", iteration: context?.iteration ?? null, consecutive_trips: context?.consecutiveTrips ?? null, max_consecutive_trips: context?.maxConsecutiveTrips ?? null, answer: action });
				return { action };
			},
		});
		const prior = hooks?.beforeModel;
		built.config.hooks = {
			...(hooks ?? {}),
			beforeModel: async (context) => {
				coverage(context);
				await beforeModel();
				const control = prior ? await prior(context) : undefined;
				// As the extension's hook: no request after the switch is asked.
				return session.switchQueued ? { ...control, stop: true } : control;
			},
		};
		// The language-server tools replace the SDK's check_file by name, as
		// the extension's own does; the diagnostics after edits are hooks
		// beside the session's (beforeTool and afterTool, which no other has).
		if (browserTools.length > 0) built.config.extraTools = [...(built.config.extraTools ?? []), ...browserTools];
		if (lsp) {
			built.config.extraTools = [...(built.config.extraTools ?? []), ...lspTools];
			if (lspHooks) built.config.hooks = sdk.mergeAgentHooks([built.config.hooks, lspHooks]);
		}
		// The extension's switch tool, in plan mode only.
		built.config = withSwitchTool(built.config, mode, switchTool);
		// With a script, the tools of the extension's approval categories
		// ask and the script decides; any other tool runs without asking, as
		// in the extension. Without a script every tool runs, as before. A
		// tool the arm disables stays disabled.
		if (user.scripted) for (const tool of user.asking) built.toolPolicies[tool] = { ...(built.toolPolicies[tool] ?? {}), autoApprove: false };
		return { config: built.config, localRuntime: built.localRuntime, toolPolicies: built.toolPolicies, interactive };
	};

	// agentError is the last error the agent reported, for the last line.
	let agentError = null;
	// guardStop is the first trip of a guard the arm's stop_on names (D100);
	// every trip is noted either way.
	let guardStop = null;
	const stopOn = arm.guards.stop_on ?? [];
	let unsubscribe = () => {};
	const follow = (id) => {
		unsubscribe();
		unsubscribe =
			core.subscribe(
				(event) => {
					out("event", { event });
					const inner = event?.payload?.event;
					if (event?.type !== "agent_event" || (event.payload.teamRole ?? "lead") !== "lead") return;
					if (inner?.type === "iteration_start") user.iteration();
					if (inner?.type === "error") agentError = describe(inner.error).message;
					const breach = limitBreach(arm, inner);
					if (breach && !limitProblems.includes(breach)) {
						limitProblems.push(breach);
						note("guard_limit_breach", { reason: breach });
					}
					const trip = guardTrip(inner);
					if (trip) {
						note("guard_trip", trip);
						if (guardStop === null && stopsOn(stopOn, trip)) {
							guardStop = trip;
							note("guard_stop", trip);
							core.abort(session.id, "the first guard trip").catch((err) => note("abort_failed", { error: describe(err) }));
						}
					}
				},
				{ sessionId: id },
			) ?? (() => {});
	};
	follow(session.id);

	// A mode switch as the extension makes it (sdk-mode-coordinator.ts):
	// the live messages and the saved compaction state, a session of the
	// same id started again in the new mode with them, the old one stopped.
	const switchMode = async (to, source) => {
		const from = session.mode;
		const messages = await core.readLiveMessages(session.id);
		const compaction = await core.readSessionCompactionState(session.id).catch(() => undefined);
		await core.stop(session.id).catch((err) => note("stop_failed", { error: describe(err) }));
		session.mode = to;
		follow(session.id);
		await core.start({ ...startInput(session.id, to), initialMessages: messages, initialCompactionState: compaction });
		note("mode_switched", { session: session.id, from, to, source, messages: messages.length, compaction_carried: compaction !== undefined });
	};
	// A restore of the messages (D86): a new session, the conversation up to
	// the checkpoint, the old one stopped. Every counter and guard of the SDK
	// starts again in it.
	const fork = async ({ checkpoint, workspace }) => {
		const from = session.id;
		const id = `${job.session_id}-fork${++session.forks}`;
		const res = await core.restore({ sessionId: from, checkpointRunCount: checkpoint, start: startInput(id, session.mode), restore: { messages: true, workspace } });
		const to = res?.sessionId ?? res?.startResult?.sessionId ?? id;
		await core.stop(from).catch((err) => note("stop_failed", { error: describe(err) }));
		session.id = to;
		follow(to);
		note("fork", {
			from,
			to,
			checkpoint,
			checkpoint_ref: res?.checkpoint?.ref ?? null,
			workspace,
			messages: res?.messages?.length ?? null,
			restarted: ["iterations", "consecutive mistakes", "loop guards", "compaction state"],
		});
	};

	// 5b. A task that asks for it gets its workspace as a git repository,
	// the seed its first commit: the SDK's checkpoints are commits in it,
	// and a workspace that is not a repository has none.
	if (job.workspace_git) {
		const git = (...args) => execFileSync("git", args, { cwd: job.workspace, encoding: "utf8" }).trim();
		try {
			// In the runner's own fresh home, so the SDK's git commands read
			// it too: the workspace is mounted from the host and may belong
			// to another user, and a checkpoint is a commit, which needs an
			// author.
			git("config", "--global", "--add", "safe.directory", "*");
			git("config", "--global", "user.name", "automaticum");
			git("config", "--global", "user.email", "automaticum@localhost");
			git("init", "-q");
			git("add", "-A");
			git("commit", "-q", "--allow-empty", "-m", "the task's seed");
			note("workspace_git", { head: git("rev-parse", "HEAD") });
		} catch (err) {
			end("refused", { reason: "the workspace cannot be made a git repository: " + describe(err).message, sdk: sdkFound });
		}
	}

	// 6. The wall limit is ours: the SDK has none.
	armWall();
	// A session the user may speak to again after it ends stays open; it is
	// stopped below.
	if (interactive)
		note("interactive", {
			why: user.continues ? "the scripted user may speak after a run of the session ends (a resume, a switch, a fork, a plan or a completion)" : "the agent may switch itself to act mode",
		});

	let started;
	let failure;
	try {
		started = await core.start({ ...startInput(session.id, session.mode), prompt: job.prompt });
		// The user may speak again when a run of the session ends: the second
		// half of its own cancel, switch or fork, or what a plan or a
		// completion rule says.
		// A switch the agent asked for comes first, as the extension applies
		// it when the session goes idle, before anything else: the session in
		// act mode, continued without a word from the user.
		let last = started?.result;
		while (!wallFired && guardStop === null) {
			let say;
			if (session.switchQueued) {
				session.switchQueued = false;
				await switchMode("act", "agent");
				say = { prompt: ACT_MODE_CONTINUATION_PROMPT };
			} else {
				say = user.next(last, session.mode);
				if (say === null) break;
				if (say.mode && say.mode !== session.mode) await switchMode(say.mode, "user");
				if (say.fork) await fork(say.fork);
			}
			const more = await core.send({ sessionId: session.id, prompt: say.prompt });
			if (more) last = more;
		}
		if (started && last) started = { ...started, result: last };
		if (interactive) await core.stop(session.id).catch((err) => note("stop_failed", { error: describe(err) }));
	} catch (err) {
		failure = err;
	}
	clearTimeout(wall);
	const cut = await wire.close();
	if (cut > 0) note("wire_cut", { responses_still_being_read: cut });
	await core.dispose("run over").catch((err) => note("dispose_failed", { error: describe(err) }));

	const result = started?.result;
	const fields = {
		sdk: sdkFound,
		read_back: problems === null ? "the SDK did not report its resolved configuration" : "compared",
		requests: wire.count(),
		// The agent's requests the server answered: none, and an agent
		// that ended in error never reached the model (the harness then
		// says ABORTED, not what the oracle says of an untouched workspace).
		agent_requests_answered: wire.answered(),
		agent_error: result?.finishReason === "error" ? agentError : null,
		questions_answered: user.counts.questions,
		user: user.scripted ? user.counts : null,
		agent_end: result?.finishReason ?? "",
		// The agent claims success when it ends its task by itself.
		claimed_success: result ? result.finishReason === "completed" : null,
		usage: result?.usage ?? null,
		iterations: result?.iterations ?? null,
	};
	if (problems !== null && problems.length > 0) end("invalid", { ...fields, reason: "the session is not the arm", problems });
	if (limitProblems.length > 0) end("invalid", { ...fields, reason: "the session is not the arm", problems: limitProblems });
	if (problems === null && !failure) end("invalid", { ...fields, reason: fields.read_back, problems: [fields.read_back] });
	if (guardStop !== null) {
		const at = guardStop.iteration === null ? "" : ` at turn ${guardStop.iteration}`;
		end("guard_stop", { ...fields, reason: `the first guard trip: ${guardStop.guard}${guardStop.phase ? " (" + guardStop.phase + ")" : ""}${at}`, guard_stop: guardStop });
	}
	if (wallFired) end("wall_limit", { ...fields, reason: `the wall limit of ${job.wall_s} s` });
	if (failure) end("error", { ...fields, reason: describe(failure).message, error: describe(failure) });
	end("completed", fields);
}

main().catch((err) => {
	// Anything not foreseen: say so in the last line rather than die silent.
	out("end", { outcome: "error", reason: "the runner failed: " + describe(err).message, error: describe(err), sdk: { release: "", package_sha256: "" } });
	process.exit(1);
});
