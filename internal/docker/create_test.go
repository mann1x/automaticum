package docker

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

// A container's limits reach the engine in HostConfig: the cpuset (D160)
// beside the CPU quota, and nothing when it is not set.
func TestCreateHostConfig(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "engine.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Skipf("no unix socket: %v", err)
	}
	var bodies []map[string]json.RawMessage
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/containers/create") {
			var b map[string]json.RawMessage
			json.NewDecoder(r.Body).Decode(&b)
			bodies = append(bodies, b)
			w.Write([]byte(`{"Id":"c1"}`))
			return
		}
		w.Write([]byte(`{"MinAPIVersion":"1.24"}`))
	})}
	go srv.Serve(ln)
	defer srv.Close()

	c := New(sock)
	for _, s := range []Spec{{Image: "i", NanoCPUs: 2e9, CpusetCpus: "0-15"}, {Image: "i", NanoCPUs: 2e9}} {
		if _, err := c.Create(context.Background(), s); err != nil {
			t.Fatal(err)
		}
	}
	var pinned, free struct {
		NanoCpus   int64
		CpusetCpus *string
	}
	json.Unmarshal(bodies[0]["HostConfig"], &pinned)
	json.Unmarshal(bodies[1]["HostConfig"], &free)
	if pinned.NanoCpus != 2e9 || pinned.CpusetCpus == nil || *pinned.CpusetCpus != "0-15" {
		t.Errorf("pinned: %s", bodies[0]["HostConfig"])
	}
	if free.CpusetCpus != nil {
		t.Errorf("a cpuset was sent unasked: %s", bodies[1]["HostConfig"])
	}
}
