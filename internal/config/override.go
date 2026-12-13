package config

import (
	"encoding/json"
	"fmt"

	"github.com/mann1x/automaticum/internal/human"
)

// Overrides are the values an arm states in place of the plugin's own
// resolution, each as the line that heads run show, report batch and
// compare and warns at run start (D165, 2026-12-13): an output cap
// (model.output_tokens above 0) and a thinking budget in tokens
// (thinking.budget_tokens). Either is allowed, but never silently: left
// out, the SDK resolves both as the plugin does, from the context window
// and the thinking effort. Nil when the arm states neither.
func (a *Arm) Overrides() []string {
	var out []string
	if a.Model.OutputTokens != nil && *a.Model.OutputTokens > 0 {
		out = append(out, fmt.Sprintf("OVERRIDE: output cap %s tokens, stated by the arm (plugin default: the SDK's own rule from the context window)",
			human.Count(int64(*a.Model.OutputTokens))))
	}
	if a.Thinking.BudgetTokens != nil {
		out = append(out, fmt.Sprintf("OVERRIDE: thinking budget %s tokens, stated by the arm (plugin default: the SDK's rule from the effort and the output cap)",
			human.Count(int64(*a.Thinking.BudgetTokens))))
	}
	return out
}

// ResolvedOverrides is Overrides of a resolved arm as a run's record holds
// it (Arm.Resolved, JSON). A record that cannot be read has none.
func ResolvedOverrides(resolved json.RawMessage) []string {
	if len(resolved) == 0 {
		return nil
	}
	var a Arm
	if json.Unmarshal(resolved, &a) != nil {
		return nil
	}
	return a.Overrides()
}
