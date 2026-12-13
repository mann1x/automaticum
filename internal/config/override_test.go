package config

import (
	"strings"
	"testing"
)

// An arm that states its own output cap or thinking budget is valid, but
// says so (D165); the same lines come back from its resolved record.
func TestOverrides(t *testing.T) {
	dir := arms(t, map[string]string{
		"plain":  good,
		"cap":    strings.Replace(good, "output_tokens = 0", "output_tokens = 32000", 1),
		"budget": strings.Replace(good, "[thinking]\n", "[thinking]\nbudget_tokens = 16000\n", 1),
	})
	for name, want := range map[string][]string{
		"plain":  nil,
		"cap":    {"OVERRIDE: output cap 32,000 tokens, stated by the arm"},
		"budget": {"OVERRIDE: thinking budget 16,000 tokens, stated by the arm"},
	} {
		a, err := LoadArm(dir, name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		got := a.Overrides()
		if len(got) != len(want) {
			t.Fatalf("%s: %q, want %d lines", name, got, len(want))
		}
		for i := range want {
			if !strings.HasPrefix(got[i], want[i]) {
				t.Errorf("%s: %q, want it to start %q", name, got[i], want[i])
			}
		}
		back := ResolvedOverrides(a.Resolved())
		if strings.Join(back, "\n") != strings.Join(got, "\n") {
			t.Errorf("%s: from the record %q, from the arm %q", name, back, got)
		}
	}
	if ResolvedOverrides(nil) != nil || ResolvedOverrides([]byte("{")) != nil {
		t.Error("an empty or unreadable record has overrides")
	}
}
