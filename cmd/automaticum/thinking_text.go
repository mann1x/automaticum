package main

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/mann1x/automaticum/internal/human"
	"github.com/mann1x/automaticum/internal/ingest"
)

// thinkingResolvedText is run show's line of the thinking the SDK built
// (D164): the effort, the budget in tokens it worked out and the share of
// the output limit that is, and the budget message the session carried.
func thinkingResolvedText(raw json.RawMessage) string {
	var t ingest.ResolvedThinking
	if json.Unmarshal(raw, &t) != nil {
		return ""
	}
	var parts []string
	switch {
	case t.Enabled != nil && !*t.Enabled:
		parts = append(parts, "off")
	case t.Effort != "":
		parts = append(parts, "effort "+t.Effort)
	case t.Enabled != nil:
		parts = append(parts, "on")
	}
	if b := t.BudgetTokens; b != nil {
		s := "budget " + human.Count(int64(*b)) + " tokens"
		if o := t.MaxOutputTokens; o != nil && *o > 0 {
			s += fmt.Sprintf(", %s of the %s-token output limit", human.Percent(*b / *o), human.Count(int64(*o)))
		}
		parts = append(parts, s)
	}
	if t.BudgetMessage != "" {
		parts = append(parts, "budget message "+strconv.Quote(t.BudgetMessage))
	} else {
		parts = append(parts, "no budget message sent")
	}
	return strings.Join(parts, "; ")
}

// historyText is run show's line of what the reasoning-history setting
// resolved to: "auto" is measured against the server's template.
func historyText(raw json.RawMessage) string {
	var t ingest.ResolvedThinking
	if json.Unmarshal(raw, &t) != nil || t.History == nil {
		return ""
	}
	h := t.History
	s := h.Setting
	if s == "" {
		s = "?"
	}
	if h.Scope != "" {
		s += " → " + h.Scope
	}
	var how []string
	if h.Channel != "" {
		how = append(how, h.Channel+" channel")
	}
	if h.Inline != nil && *h.Inline {
		how = append(how, "the last block may be folded into the reply")
	}
	if len(how) > 0 {
		s += ", " + strings.Join(how, ", ")
	}
	if h.DecidedBy != "" {
		why := h.DecidedBy
		if h.Detail != "" {
			why += ": " + h.Detail
		}
		s += " (" + why + ")"
	}
	return s
}
