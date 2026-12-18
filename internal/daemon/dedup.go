package daemon

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/mann1x/automaticum/internal/human"
	"github.com/mann1x/automaticum/internal/store/blob"
)

// Deduper is the blob store's deduplication (D166): blob.Store.
type Deduper interface {
	DedupAll(ctx context.Context, each func(blob.DedupResult, error) error) (blob.DedupTotals, error)
	SweepChunks(ctx context.Context) (blob.SweepReport, error)
}

// dedupLogEvery is how many converted blobs a progress line stands for.
const dedupLogEvery = 50

// dedupLoop runs once at start (D166): it sweeps the live chunks no blob
// lists (left by a write the process died in), then converts the live blobs
// stored before deduplication, one at a time and resting as long as each
// took, so it never takes more than half of a core and of the disk. A
// restart goes past what is converted, reading only indexes. New blobs are
// written deduplicated, so one pass is enough.
func (d *Daemon) dedupLoop(ctx context.Context) {
	if d.Deduper == nil {
		return
	}
	if sw, err := d.Deduper.SweepChunks(ctx); err != nil {
		d.Log.Warn("chunk sweep", "error", err)
	} else if sw.Removed > 0 {
		d.Log.Info("chunk sweep", "chunks", sw.Chunks, "removed", sw.Removed, "freed", human.Bytes(sw.BytesRemoved))
	}
	start := time.Now()
	var conv int
	var before, after int64
	tot, err := d.Deduper.DedupAll(ctx, func(r blob.DedupResult, err error) error {
		if err != nil {
			d.Log.Warn("dedup: a blob stays as it was", "blob", r.Hash, "error", err)
		} else {
			conv++
			before += r.Before
			after += r.After
			if conv%dedupLogEvery == 0 {
				d.Log.Info("dedup", "converted", conv, "was", human.Bytes(before), "now", human.Bytes(after))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(r.Took):
			return nil
		}
	})
	if ctx.Err() != nil {
		return
	}
	if err != nil {
		d.Log.Error("dedup", "error", err)
		return
	}
	d.Log.Info("dedup done", "looked", tot.Looked, "converted", tot.Converted, "skipped", tot.Skipped,
		"was", human.Bytes(tot.Before), "now", human.Bytes(tot.After), "saved", human.Bytes(tot.Before-tot.After),
		"failed", len(tot.Failed), "took", human.Millis(float64(time.Since(start).Milliseconds())))
	if n := len(tot.Failed); n > 0 {
		f := tot.Failed[0]
		d.notify(ctx, Notification{Kind: "dedup", Status: "failed",
			Detail: fmt.Sprintf("%d blobs stay as they were (readable); the first, %s: %v", n, f.Hash, f.Err)})
	}
}

// handleBlobByHash streams any blob by its hash: `automaticum store cat`.
// A deduplicated blob's file is only its index, so this is how its content
// is read whole outside the daemon (D166).
func (d *Daemon) handleBlobByHash(w http.ResponseWriter, r *http.Request) {
	h := blob.Hash(r.PathValue("hash"))
	if !h.Valid() {
		fail(w, http.StatusBadRequest, "%q is not a blob hash: 64 lowercase hex characters", string(h))
		return
	}
	rd, info, err := d.Blobs.Reader(r.Context(), h)
	if err != nil {
		code := http.StatusInternalServerError
		if errors.Is(err, blob.ErrNotFound) {
			code = http.StatusNotFound
		}
		fail(w, code, "%v", err)
		return
	}
	defer rd.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	if info.Size > 0 {
		w.Header().Set("Content-Length", fmt.Sprint(info.Size))
	}
	io.Copy(w, rd)
}
