package blob

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// SweepReport is the outcome of a chunk sweep.
type SweepReport struct {
	Chunks       int   // chunk files looked at
	Listed       int   // of those, listed by a live blob
	Removed      int   // removed: no live blob lists them
	BytesRemoved int64 // their compressed bytes
}

// SweepChunks removes the live chunks that no live blob lists: those of
// blobs moved to the archive, and those a write left behind when it failed
// or the process died before its index was in place. See sweepChunks.
func (s *Store) SweepChunks(ctx context.Context) (SweepReport, error) {
	s.archiveMu.Lock()
	defer s.archiveMu.Unlock()
	return s.sweepChunks(ctx)
}

// sweepChunks is SweepChunks with the archive lock held.
//
// It is safe beside writes. Taking the write lock alone waits for every
// write in progress, so each deduplicated blob begun before the sweep has
// its index on disk when the live blobs are read; one begun after writes its
// chunks, or marks a chunk it reuses, with a time not before the sweep's
// start, and the sweep removes only what is older, looked at again under
// the chunk's lock. A blob index that cannot be read stops the sweep before
// anything is removed: the chunks it lists cannot be known.
func (s *Store) sweepChunks(ctx context.Context) (SweepReport, error) {
	var rep SweepReport
	s.gc.Lock()
	start := time.Now()
	s.gc.Unlock()

	listed := map[[32]byte]struct{}{}
	err := walkTier(ctx, s.live, TierLive, func(e entry) error {
		if e.stray {
			return nil
		}
		bf, err := openBlobFile(s.live, e.path, e.hash, TierLive)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) { // archived meanwhile
				return nil
			}
			return fmt.Errorf("blob %s: %w", e.hash, err)
		}
		bf.f.Close()
		for _, c := range bf.ix.refs {
			listed[c.sum] = struct{}{}
		}
		return nil
	})
	if err != nil {
		return rep, fmt.Errorf("blob: sweep: nothing removed: %w", err)
	}
	err = walkDir(ctx, filepath.Join(s.live, chunksDir), TierLive, func(e entry) error {
		if e.stray {
			return nil
		}
		rep.Chunks++
		var sum [32]byte
		if _, err := hex.Decode(sum[:], []byte(e.hash)); err != nil {
			return nil
		}
		if _, ok := listed[sum]; ok {
			rep.Listed++
			return nil
		}
		mu := s.lock(e.hash)
		mu.Lock()
		defer mu.Unlock()
		st, err := os.Stat(e.path)
		if err != nil || !st.ModTime().Before(start) {
			return nil
		}
		if err := os.Remove(e.path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove chunk %s: %w", e.hash, err)
		}
		rep.Removed++
		rep.BytesRemoved += st.Size()
		return nil
	})
	if err != nil {
		return rep, fmt.Errorf("blob: sweep: %w", err)
	}
	return rep, nil
}
