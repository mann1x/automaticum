package daemon

import (
	"encoding/json"
	"testing"
)

// run show's cpuset is the one the run's provenance records (D160); a run
// whose lane pinned none, or an older record, has none.
func TestRunCpuset(t *testing.T) {
	for prov, want := range map[string]string{
		`{"container":{"id":"c","cpus":2,"cpuset":"0-15"},"seed":3}`: "0-15",
		`{"container":{"id":"c","cpus":2}}`:                          "",
		``:                                                           "",
		`{"cpuset":`:                                                 "",
	} {
		if got := runCpuset(json.RawMessage(prov)); got != want {
			t.Errorf("%s: %q, want %q", prov, got, want)
		}
	}
}
