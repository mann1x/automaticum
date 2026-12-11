// From the resolved arm to the SDK's session configuration, and back: what
// the SDK says it built is compared with what the arm states.
//
// Nothing here imports the SDK, so both directions can be tested without it.
// Every guard and every compaction setting is given a value: the SDK turns
// most of them on when a field is left out, and an arm states them all.

const SAMPLER_FIELDS = {
	temperature: "temperature",
	top_p: "topP",
	top_k: "topK",
	min_p: "minP",
	typical_p: "typicalP",
	repeat_penalty: "repeatPenalty",
	repeat_last_n: "repeatLastN",
	presence_penalty: "presencePenalty",
	frequency_penalty: "frequencyPenalty",
	seed: "seed",
	stop: "stop",
	num_keep: "numKeep",
	num_gpu: "numGpu",
};

// The compaction prompts a prompt template's "# compaction: <id>" section
// supplies, by the id the extension reads them by (D164): the template's
// text first, then the arm's, then the SDK's built-in.
const TEMPLATE_COMPACTION = {
	summaryPrompt: ["replay", "summary_prompt"],
	fullSummaryPrompt: ["full", "full_summary_prompt"],
	thinkingSummaryPrompt: ["retrospective", "thinking_summary_prompt"],
	councilWriterPrompt: ["council-writer", "council_writer_prompt"],
	councilCriticPrompt: ["council-critic", "council_critic_prompt"],
	councilSynthesizerPrompt: ["council-synthesizer", "council_synthesizer_prompt"],
};

/** compactionPrompts are the compaction prompts a session is given (D164). */
export function compactionPrompts(arm, templateCompaction = {}) {
	const out = {};
	for (const [key, [id, field]] of Object.entries(TEMPLATE_COMPACTION)) {
		const text = templateCompaction?.[id]?.trim() ? templateCompaction[id] : arm.compaction[field];
		if (text?.trim()) out[key] = text;
	}
	if (arm.compaction.capped_thinking_prompt?.trim()) out.cappedThinkingPrompt = arm.compaction.capped_thinking_prompt;
	return out;
}

/** languagePrompt is what the extension adds for a Preferred Language other than English (D164). */
export function languagePrompt(systemPrompt, language) {
	if (!language || language === "en") return systemPrompt;
	return `${systemPrompt}\n\n# Preferred Language\n\nSpeak in ${language}.`;
}

// The bundled skills the SDK ships switched on. An arm lists those it wants;
// the runner switches the others off.
export const BUNDLED_SKILLS_ON_BY_DEFAULT = ["media-audio", "media-images", "media-video"];

/** unsupported lists what an arm asks for that this runner cannot do. */
export function unsupported(arm) {
	const out = [];
	if (arm.agent.approval !== "auto") out.push(`agent.approval "${arm.agent.approval}": only "auto" exists in protocol 2`);
	if (arm.agent.escalation) out.push("agent.escalation: not supported in protocol 2");
	if (arm.agent.sub_agents.spawn || arm.agent.sub_agents.teams) out.push("agent.sub_agents: not supported in protocol 2");
	if (!["act", "plan"].includes(arm.agent.mode)) out.push(`agent.mode "${arm.agent.mode}" is not act or plan`);
	if (!["off", "on", "static"].includes(arm.protocol.mode)) out.push(`protocol.mode "${arm.protocol.mode}" is not known`);
	for (const s of arm.agent.bundled_skills ?? []) {
		if (!BUNDLED_SKILLS_ON_BY_DEFAULT.includes(s)) out.push(`agent.bundled_skills: "${s}" is not a skill this runner can switch on`);
	}
	return out;
}

/**
 * buildConfig returns { config, localRuntime, toolPolicies } for
 * ClineCore.start, from the job alone.
 */
/** runSeed is the run's own seed from the batch's seed list (D159), or undefined. */
export function runSeed(job) {
	return Number.isInteger(job.seed) ? job.seed : undefined;
}

export function buildConfig(job, { systemPrompt, fetch, onConfigResolved, onReasoningLoopLimitReached, templateCompaction }) {
	const arm = job.arm;
	const config = {
		sessionId: job.session_id,
		providerId: arm.model.provider,
		modelId: arm.model.model,
		baseUrl: job.endpoint.base_url,
		cwd: job.workspace,
		workspaceRoot: job.workspace,
		systemPrompt: languagePrompt(systemPrompt, arm.agent.language),
		mode: arm.agent.mode,
		contextWindow: arm.model.context_window,
		storedProviderSettings: "ignore",
		enableTools: true,
		enableSpawnAgent: false,
		enableAgentTeams: false,
		maxToolResultChars: arm.agent.tool_result_cap,
		// Guards that are fields of the session itself.
		strongNudges: arm.guards.strong_nudges.enabled,
		toolIntentGuard: arm.guards.tool_intent.enabled,
		staleReadRewrites: arm.guards.stale_read_rewrites.enabled,
		editVerification: { mode: arm.guards.edit_verification },
		execution: {
			maxConsecutiveMistakes: arm.agent.mistake_limit,
			loopDetection: arm.guards.loop_detection.enabled
				? { softThreshold: arm.guards.loop_detection.soft, hardThreshold: arm.guards.loop_detection.hard }
				: false,
			// An empty object is "on, with the SDK's own numbers"; the limit
			// of cut turns is the arm's when it states one other than the
			// SDK's (D108).
			reasoningLoopDetection: arm.guards.reasoning_loop.enabled
				? arm.guards.reasoning_loop.max_consecutive_trips !== undefined
					? { maxConsecutiveTrips: arm.guards.reasoning_loop.max_consecutive_trips }
					: {}
				: false,
			reasoningRepetition: arm.guards.reasoning_repetition.enabled ? {} : false,
		},
		taskProgress: arm.agent.task_progress.enabled
			? { enabled: true, reminderInterval: arm.agent.task_progress.interval }
			: { enabled: false },
		checkpoint: { enabled: arm.agent.checkpoints },
		atomicProtocol:
			arm.protocol.mode === "off"
				? { mode: "off" }
				: { mode: arm.protocol.mode, maxChanges: arm.protocol.max_changes, maxTransactions: arm.protocol.max_transactions },
		compaction: arm.compaction.enabled
			? {
					enabled: true,
					strategy: arm.compaction.strategy,
					keepRecentMessages: arm.compaction.keep_recent_messages,
					councilEnabled: arm.compaction.council,
					thinkingSummaryEnabled: arm.compaction.thinking_summary,
					cappedThinkingEnabled: arm.compaction.capped_thinking,
					forceFullFromCompaction: arm.compaction.force_full_from,
					...compactionPrompts(arm, templateCompaction),
				}
			: { enabled: false, ...compactionPrompts(arm, templateCompaction) },
		fetch,
		onConfigResolved,
		// What the run does at the reasoning-loop limit is the arm's stop_on
		// (D108). An SDK release whose core does not pass this on ends the
		// run anyway; the runner then finds the run invalid (limitBreach).
		...(onReasoningLoopLimitReached ? { onReasoningLoopLimitReached } : {}),
	};
	if (job.endpoint.api_key) config.apiKey = job.endpoint.api_key;
	if (arm.agent.max_iterations > 0) config.maxIterations = arm.agent.max_iterations;
	if (arm.model.output_tokens > 0) config.maxTokensPerTurn = arm.model.output_tokens;
	if (arm.agent.tool_result_format) config.toolResultFormat = arm.agent.tool_result_format;

	// Thinking and sampler: owned by the model tag (send nothing) or by the arm.
	if (arm.thinking.owner === "arm") {
		config.thinking = arm.thinking.enabled;
		if (arm.thinking.effort) config.reasoningEffort = arm.thinking.effort;
		if (arm.thinking.budget_tokens !== undefined) config.thinkingBudgetTokens = arm.thinking.budget_tokens;
	}
	// The thinking budget message (D164). The plugin keeps it in the stored
	// provider settings' sampling, which a session started with
	// storedProviderSettings "ignore" never reads; so the runner hands it
	// where each reader looks: the provider configuration's sampling (the
	// request: reasoning_budget_message on llama-server and opencoti,
	// think_budget_message on Ollama) and compaction's
	// cappedThinkingBudgetMessage (the capped-thinking and struggle checks).
	const budgetMessage = arm.thinking.owner === "arm" ? arm.thinking.budget_message || undefined : undefined;
	if (budgetMessage !== undefined) config.compaction = { ...config.compaction, cappedThinkingBudgetMessage: budgetMessage };
	// How much earlier reasoning goes back in the history (D103). The SDK
	// reads it from the provider configuration; the arm leaves it out when
	// it is "auto" with inlining, which is what the SDK does unasked.
	const history = {};
	if (arm.thinking.reasoning_history !== undefined) history.reasoningHistory = arm.thinking.reasoning_history;
	if (arm.thinking.reasoning_inline !== undefined) history.reasoningInline = arm.thinking.reasoning_inline;
	// The run's own seed (protocol 14, D159): the batch's seed list gives
	// each run one, sent with every request whoever owns the sampler; the
	// harness refuses an arm that states a seed of its own.
	const seed = runSeed(job);
	const sampling = {};
	if (arm.sampler.owner === "arm") {
		for (const [from, to] of Object.entries(SAMPLER_FIELDS)) {
			if (arm.sampler[from] !== undefined) sampling[to] = arm.sampler[from];
		}
	}
	if (seed !== undefined) sampling.seed = seed;
	if (budgetMessage !== undefined) sampling.thinkBudgetMessage = budgetMessage;
	if (arm.thinking.owner === "arm" && arm.thinking.level) sampling.reasoningLevel = arm.thinking.level;
	// The plugin's provider settings that are not the sampler (D164).
	const provider = { ...history, ...providerExtras(arm) };
	// The SDK drops a provider configuration whose provider is not the
	// session's own.
	if (arm.sampler.owner === "arm" || Object.keys(sampling).length > 0) {
		config.providerConfig = { providerId: arm.model.provider, modelId: arm.model.model, sampling, ...provider };
	} else if (Object.keys(provider).length > 0) {
		config.providerConfig = { providerId: arm.model.provider, modelId: arm.model.model, ...provider };
	}

	const toolPolicies = {};
	for (const name of arm.agent.disabled_tools ?? []) toolPolicies[name] = { enabled: false };

	return { config, localRuntime: { configExtensions: [...(arm.agent.config_extensions ?? [])] }, toolPolicies };
}

/**
 * providerExtras are the provider configuration's fields the plugin sets
 * that are neither the sampler nor the reasoning history (D164): the
 * request timeout (Ollama and xOllama), the read size limit, the
 * generation notices (opencoti and xOllama).
 */
export function providerExtras(arm) {
	const out = {};
	if (arm.model.request_timeout_s > 0) out.timeoutMs = arm.model.request_timeout_s * 1000;
	if (arm.agent.read_limit !== undefined) {
		out.tools = arm.agent.read_limit > 0 ? { readLimitEnabled: true, readLimitChars: arm.agent.read_limit } : { readLimitEnabled: false };
	}
	const n = arm.agent.notices;
	if (n) {
		out.notices = Object.fromEntries(
			Object.entries({
				enabled: n.enabled,
				thinkSteps: n.think_steps,
				answerSteps: n.answer_steps,
				thinkTemplates: n.think_templates,
				answerTemplates: n.answer_templates,
			}).filter(([, v]) => v !== undefined),
		);
	}
	return out;
}

function same(a, b) {
	if (a === b) return true;
	if (typeof a !== "object" || typeof b !== "object" || a === null || b === null) return false;
	if (Array.isArray(a) !== Array.isArray(b)) return false;
	const ka = Object.keys(a).filter((k) => a[k] !== undefined);
	const kb = Object.keys(b).filter((k) => b[k] !== undefined);
	return ka.length === kb.length && ka.every((k) => same(a[k], b[k]));
}

const show = (v) => (v === undefined ? "nothing" : JSON.stringify(v));

// The session fields the runner sets and expects to read back as it set them.
const READ_BACK = [
	"mode", "contextWindow", "maxToolResultChars", "maxIterations", "maxTokensPerTurn",
	"enableTools", "enableSpawnAgent", "enableAgentTeams",
	"strongNudges", "toolIntentGuard", "staleReadRewrites", "editVerification",
	"execution", "taskProgress", "checkpoint", "atomicProtocol", "compaction",
	"thinking", "reasoningEffort", "thinkingBudgetTokens",
];

/**
 * compareResolved returns what differs between what the runner asked for and
 * what the SDK reports it built. An empty list means the session is the arm.
 *
 * `wroteGlobalSettings` says the runner itself wrote the global settings
 * file (to switch bundled skills off); a file it did not write is a leftover.
 */
export function compareResolved(job, config, resolved, { wroteGlobalSettings = false } = {}) {
	const arm = job.arm;
	const out = [];
	const differ = (what, want, got) => {
		if (!same(want, got)) out.push(`${what}: the arm gives ${show(want)}, the session has ${show(got)}`);
	};
	differ("model.provider", arm.model.provider, resolved.providerId);
	differ("model.model", arm.model.model, resolved.modelId);
	differ("endpoint address", config.baseUrl, resolved.baseUrl);
	differ("model.context_window", arm.model.context_window, resolved.contextWindow);

	const src = resolved.sources ?? {};
	if (src.storedProviderSettings === "merged") out.push("a stored provider profile was merged into the session");
	for (const field of src.inheritedFromStoredProfile ?? []) out.push(`${field} was inherited from a stored provider profile`);
	if (src.globalSettingsPresent && !wroteGlobalSettings) out.push("a global settings file was present that the runner did not write");

	if (arm.thinking.owner === "arm") {
		differ("thinking.enabled", arm.thinking.enabled, resolved.thinking?.enabled);
		differ("thinking.effort", arm.thinking.effort || undefined, resolved.thinking?.effort);
		// A budget the arm states must survive. One the arm does not state
		// is derived by the SDK from the effort; that is reported by
		// derivedFromArm, not refused.
		if (arm.thinking.budget_tokens !== undefined) {
			differ("thinking.budget_tokens", arm.thinking.budget_tokens, resolved.thinking?.budgetTokens);
		}
	} else {
		for (const [k, v] of Object.entries(resolved.thinking ?? {})) {
			if (v !== undefined) out.push(`thinking is owned by the model tag, but the session has thinking.${k} = ${show(v)}`);
		}
	}
	const sampling = Object.fromEntries(Object.entries(resolved.sampling ?? {}).filter(([, v]) => v !== undefined));
	// The thinking budget message rides in the sampling (D164): it is the
	// arm's thinking, read back on its own line.
	const message = arm.thinking.owner === "arm" ? arm.thinking.budget_message || undefined : undefined;
	if (message !== undefined || sampling.thinkBudgetMessage !== undefined) {
		differ("thinking.budget_message", message, sampling.thinkBudgetMessage);
		delete sampling.thinkBudgetMessage;
	}
	const level = arm.thinking.owner === "arm" ? arm.thinking.level || undefined : undefined;
	if (level !== undefined || sampling.reasoningLevel !== undefined) {
		differ("thinking.level", level, sampling.reasoningLevel);
		delete sampling.reasoningLevel;
	}
	const want = { ...(config.providerConfig?.sampling ?? {}) };
	delete want.thinkBudgetMessage;
	delete want.reasoningLevel;
	if (arm.sampler.owner === "arm") {
		differ("sampler", want, sampling);
	} else if (want.seed !== undefined) {
		// The model tag owns the sampler; the run's seed alone is sent.
		differ("sampler", want, sampling);
	} else if (Object.keys(sampling).length > 0) {
		out.push(`the sampler is owned by the model tag, but the session has ${show(sampling)}`);
	}

	// How much earlier reasoning goes back (D103), where the SDK reports it
	// (4.100.260 on): the setting must be the arm's. What "auto" resolved
	// to is the record's, in this note, and is not compared.
	const history = resolved.reasoningHistory;
	if (history && typeof history === "object") {
		differ("thinking.reasoning_history", arm.thinking.reasoning_history ?? "auto", history.setting);
	}

	const session = resolved.session ?? {};
	for (const key of READ_BACK) differ(`session ${key}`, config[key], session[key]);
	// Stated only: left out, the SDK's own value is not the arm's to compare.
	if (config.toolResultFormat !== undefined) differ("agent.tool_result_format", config.toolResultFormat, session.toolResultFormat);
	// The provider configuration's own fields, where the SDK reports them.
	const prov = resolved.provider;
	if (prov && typeof prov === "object") {
		const extras = providerExtras(arm);
		if (extras.timeoutMs !== undefined) differ("model.request_timeout_s", extras.timeoutMs, prov.timeoutMs);
		if (extras.tools !== undefined) {
			const tools = prov.tools ?? {};
			differ("agent.read_limit", extras.tools, { readLimitEnabled: tools.readLimitEnabled, readLimitChars: tools.readLimitChars });
		}
		if (extras.notices !== undefined) differ("agent.notices", extras.notices, prov.notices);
	}
	return out;
}

/**
 * derivedFromArm lists values the SDK worked out from what the arm states,
 * so the record holds them although no arm field does.
 */
export function derivedFromArm(job, resolved) {
	const out = {};
	const arm = job.arm;
	if (arm.thinking.owner === "arm" && arm.thinking.budget_tokens === undefined && resolved.thinking?.budgetTokens !== undefined) {
		out.thinking_budget_tokens = resolved.thinking.budgetTokens;
	}
	if (!(arm.model.output_tokens > 0) && resolved.maxOutputTokens !== undefined) out.max_output_tokens = resolved.maxOutputTokens;
	return out;
}
