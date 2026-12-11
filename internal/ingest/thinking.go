package ingest

import (
	"encoding/json"

	"github.com/mann1x/automaticum/internal/store"
)

// ThinkingResolved is the finding that says how the session's thinking was
// built (D164): the effort, the budget in tokens the SDK worked out from it
// and the output limit that budget is a share of, the budget message the
// session carried, and what the reasoning-history setting resolved to
// ("auto" is measured against the server's template). From the runner's
// config_resolved note, on every run whose runner noted one; it judges
// nothing.
const ThinkingResolved = "thinking_resolved"

// ResolvedThinking is a session's thinking as the SDK resolved it.
type ResolvedThinking struct {
	Enabled         *bool            `json:"enabled,omitempty"`
	Effort          string           `json:"effort,omitempty"`
	BudgetTokens    *float64         `json:"budget_tokens,omitempty"`
	MaxOutputTokens *float64         `json:"max_output_tokens,omitempty"`
	ContextWindow   *float64         `json:"context_window,omitempty"`
	BudgetMessage   string           `json:"budget_message,omitempty"`
	History         *ResolvedHistory `json:"reasoning_history,omitempty"`
}

// ResolvedHistory is the SDK's report of the reasoning-history setting
// (4.100.260 on): the setting, the scope it resolved to (all, last, none),
// the channel the reasoning goes back on, whether the last block is folded
// into the reply, what decided it and why.
type ResolvedHistory struct {
	Setting   string `json:"setting,omitempty"`
	Scope     string `json:"scope,omitempty"`
	Channel   string `json:"channel,omitempty"`
	Inline    *bool  `json:"inline,omitempty"`
	DecidedBy string `json:"decided_by,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// resolvedThinking reads the thinking part of a config_resolved note's
// resolved configuration; nil when it says nothing of thinking.
func resolvedThinking(raw json.RawMessage) *ResolvedThinking {
	if len(raw) == 0 {
		return nil
	}
	var r struct {
		ContextWindow   *float64 `json:"contextWindow"`
		MaxOutputTokens *float64 `json:"maxOutputTokens"`
		Thinking        struct {
			Enabled      *bool    `json:"enabled"`
			Effort       string   `json:"effort"`
			BudgetTokens *float64 `json:"budgetTokens"`
		} `json:"thinking"`
		Sampling struct {
			ThinkBudgetMessage string `json:"thinkBudgetMessage"`
		} `json:"sampling"`
		Session struct {
			Compaction struct {
				Message string `json:"cappedThinkingBudgetMessage"`
			} `json:"compaction"`
		} `json:"session"`
		History *struct {
			Setting   string `json:"setting"`
			Scope     string `json:"scope"`
			Channel   string `json:"channel"`
			Inline    *bool  `json:"inline"`
			DecidedBy string `json:"decidedBy"`
			Detail    string `json:"detail"`
		} `json:"reasoningHistory"`
	}
	if json.Unmarshal(raw, &r) != nil {
		return nil
	}
	t := &ResolvedThinking{Enabled: r.Thinking.Enabled, Effort: r.Thinking.Effort, BudgetTokens: r.Thinking.BudgetTokens,
		MaxOutputTokens: r.MaxOutputTokens, ContextWindow: r.ContextWindow, BudgetMessage: r.Sampling.ThinkBudgetMessage}
	if t.BudgetMessage == "" {
		t.BudgetMessage = r.Session.Compaction.Message
	}
	if h := r.History; h != nil {
		t.History = &ResolvedHistory{Setting: h.Setting, Scope: h.Scope, Channel: h.Channel, Inline: h.Inline, DecidedBy: h.DecidedBy, Detail: h.Detail}
	}
	if *t == (ResolvedThinking{}) {
		return nil
	}
	return t
}

// thinkingResolved writes the thinking_resolved finding.
func thinkingResolved(runID string, ev *Events, res *Result) {
	if ev.Resolved == nil {
		return
	}
	raw, _ := json.Marshal(ev.Resolved)
	res.Findings = append(res.Findings, store.Finding{RunID: runID, Detector: ThinkingResolved, DetectorVersion: Versions[ThinkingResolved],
		Severity: "info", Count: 1, Evidence: raw})
}
