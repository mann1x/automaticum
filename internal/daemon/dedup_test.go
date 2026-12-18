package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mann1x/automaticum/internal/store/blob"
)

type fakeDeduper struct {
	swept, passes int
	results       []blob.DedupResult
	errs          []error
}

func (f *fakeDeduper) SweepChunks(context.Context) (blob.SweepReport, error) {
	f.swept++
	return blob.SweepReport{}, nil
}

func (f *fakeDeduper) DedupAll(ctx context.Context, each func(blob.DedupResult, error) error) (blob.DedupTotals, error) {
	f.passes++
	var t blob.DedupTotals
	for i, r := range f.results {
		if f.errs[i] != nil {
			t.Failed = append(t.Failed, blob.Failure{Hash: r.Hash, Err: f.errs[i]})
		} else {
			t.Converted++
		}
		if err := each(r, f.errs[i]); err != nil {
			return t, err
		}
	}
	return t, nil
}

// One pass at start: the sweep, then every blob, resting between them;
// a failed blob is notified and does not stop the pass.
func TestDedupLoop(t *testing.T) {
	g := newRig(t, false)
	f := &fakeDeduper{
		results: []blob.DedupResult{{Hash: "a", Converted: true, Took: time.Millisecond}, {Hash: "b", Took: time.Millisecond}, {Hash: "c", Converted: true}},
		errs:    []error{nil, errors.New("disk"), nil},
	}
	g.d.Deduper = f
	g.d.init()
	g.d.dedupLoop(context.Background())
	if f.swept != 1 || f.passes != 1 {
		t.Fatalf("swept %d, passes %d", f.swept, f.passes)
	}
	// Without a deduper nothing runs.
	g.d.Deduper = nil
	g.d.dedupLoop(context.Background())
}

// Any blob reads whole by its hash: `store cat`.
func TestBlobByHash(t *testing.T) {
	g := newRig(t, false)
	h := blob.Hash(strings.Repeat("ab", 32))
	g.d.Blobs = memBlobs{h: "line one\nno newline at the end"}
	get := func(path string) (int, string) {
		req, _ := http.NewRequest("GET", g.srv.URL+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	if code, body := get("/v1/blobs/" + string(h)); code != 200 || body != "line one\nno newline at the end" {
		t.Errorf("blob: %d %q", code, body)
	}
	if code, _ := get("/v1/blobs/nothex"); code != 400 {
		t.Errorf("a bad hash: %d", code)
	}
}
