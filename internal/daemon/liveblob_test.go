package daemon

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"testing"
)

// A run in flight serves its wire capture so far, complete lines only, and
// its events as held, both marked partial; a finished run still reads the
// store.
func TestLiveBlob(t *testing.T) {
	g := newRig(t, false)
	g.d.RunsDir = t.TempDir()
	get := func(kind string) (int, string, string) {
		req, _ := http.NewRequest("GET", g.srv.URL+"/v1/runs/r9/blobs/"+kind, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, resp.Header.Get(PartialHeader), string(b)
	}

	// Not in flight: the store, which has no such run.
	if code, p, _ := get("wire"); code != 404 || p != "" {
		t.Errorf("not in flight: %d %q", code, p)
	}

	f := &flight{runID: "r9", lines: [][]byte{[]byte(`{"type":"a"}`), []byte(`{"type":"b"}`)}, first: 0}
	g.d.mu.Lock()
	g.d.flights = map[string]*flight{"lane-1": f}
	g.d.mu.Unlock()

	if code, p, body := get("wire"); code != 404 || p != "" || body == "" {
		t.Errorf("no request yet: %d %q %q", code, p, body)
	}
	out := filepath.Join(g.d.RunsDir, "r9", "out")
	os.MkdirAll(out, 0o755)
	os.WriteFile(filepath.Join(out, "wire.jsonl"), []byte("{\"seq\":1}\n{\"seq\":2}\n{\"seq\":3,\"half"), 0o644)
	if code, p, body := get("wire"); code != 200 || p == "" || body != "{\"seq\":1}\n{\"seq\":2}\n" {
		t.Errorf("wire: %d %q %q", code, p, body)
	}
	if code, p, body := get("events"); code != 200 || p == "" || body != "{\"type\":\"a\"}\n{\"type\":\"b\"}\n" {
		t.Errorf("events: %d %q %q", code, p, body)
	}
	if code, p, _ := get("oracle"); code != 404 || p != "" {
		t.Errorf("another kind: %d %q", code, p)
	}
}
