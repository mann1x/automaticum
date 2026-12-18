package blob

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// DedupResult is what Dedup did to one live blob.
type DedupResult struct {
	Hash Hash
	// Converted is true when the blob was rewritten in the deduplicated
	// form; otherwise Skipped says why not.
	Converted bool
	Skipped   string
	Chunks    int
	Before    int64 // compressed bytes of the file it replaced
	After     int64 // compressed bytes it added: the index and the chunks no blob had
	Took      time.Duration
}

// Dedup rewrites a live self-contained blob (format version 1) in the
// deduplicated form (D166). The blob keeps its hash, so nothing that refers
// to it changes, and its modification time, so its age for the archive does
// not either. The new form is read back in full and must hash to the blob's
// name before it replaces the old file; a blob that changed meanwhile is
// left alone. A blob already deduplicated, or whose content is one chunk,
// is skipped.
func (s *Store) Dedup(ctx context.Context, h Hash) (res DedupResult, err error) {
	res.Hash = h
	start := time.Now()
	defer func() { res.Took = time.Since(start) }() // res is the result, so this reaches the caller
	if !h.Valid() {
		return res, fmt.Errorf("%w: %q", ErrInvalidHash, string(h))
	}
	s.gc.RLock()
	defer s.gc.RUnlock()

	path := blobPath(s.live, h)
	bf, err := openBlobFile(s.live, path, h, TierLive)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return res, fmt.Errorf("%w: %s is not on the live tier", ErrNotFound, h)
		}
		return res, fmt.Errorf("blob %s: %w", h, err)
	}
	if bf.ix.refs != nil {
		bf.f.Close()
		res.Skipped = "already deduplicated"
		return res, nil
	}
	if bf.ix.total <= cdcMin {
		bf.f.Close()
		res.Skipped = "one chunk"
		return res, nil
	}
	res.Before = bf.info.CompressedSize
	mod := bf.info.ModTime
	rd := &reader{s: s, ctx: ctx, bf: bf, comp: s.getBuf(0), buf: s.getBuf(int(min(bf.ix.chunkSize, max(bf.ix.total, 1))))}
	defer rd.Close()

	buf := s.getBuf(cdcMax)
	defer s.putBuf(buf)
	ch := newChunker(rd, buf)
	first, err := ch.next()
	if err != nil {
		return res, fmt.Errorf("blob %s: dedup: read: %w", h, err)
	}
	head := append(s.getBuf(len(first)), first...)
	defer s.putBuf(head)
	second, err := ch.next()
	if err == io.EOF {
		res.Skipped = "one chunk"
		return res, nil
	}
	if err != nil {
		return res, fmt.Errorf("blob %s: dedup: read: %w", h, err)
	}
	w, err := s.writeRefs(ctx, [][]byte{head, second}, ch)
	if err != nil {
		return res, fmt.Errorf("blob %s: dedup: %w", h, err)
	}
	renamed := false
	defer func() {
		if !renamed {
			_ = os.Remove(w.tmp)
		}
		s.untrack(w.tmp)
	}()
	if w.h != h {
		return res, fmt.Errorf("blob %s (%s): %w: content hashes to %s", h, path, ErrCorrupt, w.h)
	}
	info, err := s.verifyPath(ctx, s.live, w.tmp, h, TierLive)
	if err != nil {
		return res, fmt.Errorf("blob %s: dedup: the new form does not read back: %w", h, err)
	}
	if err := s.callHook("dedup-verified"); err != nil {
		return res, err
	}
	_ = os.Chtimes(w.tmp, mod, mod)

	mu := s.lock(h)
	mu.Lock()
	defer mu.Unlock()
	st, err := os.Stat(path)
	if err != nil || st.Size() != res.Before || !st.ModTime().Equal(mod) {
		res.Skipped = "changed meanwhile"
		return res, nil
	}
	if err := os.Rename(w.tmp, path); err != nil {
		return res, fmt.Errorf("blob %s: dedup: rename into place: %w", h, err)
	}
	renamed = true
	syncDir(filepath.Dir(path))
	res.Converted, res.Chunks, res.After = true, w.chunks, info.CompressedSize+w.newBytes
	return res, nil
}

// DedupTotals sums a DedupAll pass.
type DedupTotals struct {
	Looked    int // live blobs looked at
	Converted int
	Skipped   int   // already deduplicated, one chunk, or changed meanwhile
	Before    int64 // compressed bytes of the files replaced
	After     int64 // compressed bytes added for them
	Failed    []Failure
}

// DedupAll converts every live self-contained blob of more than one chunk,
// one at a time, in hash order; a pass stopped and started again goes past
// the converted ones quickly, reading only their index. each, when set, is
// called after every blob that was converted or failed, and may pace the
// pass (it runs between two blobs); an error from it stops the pass.
func (s *Store) DedupAll(ctx context.Context, each func(DedupResult, error) error) (DedupTotals, error) {
	var t DedupTotals
	err := walkTier(ctx, s.live, TierLive, func(e entry) error {
		if e.stray {
			return nil
		}
		t.Looked++
		res, err := s.Dedup(ctx, e.hash)
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case errors.Is(err, ErrNotFound): // archived meanwhile
			t.Skipped++
			return nil
		case err != nil:
			t.Failed = append(t.Failed, Failure{Hash: e.hash, Tier: TierLive, Path: e.path, Err: err})
		case res.Converted:
			t.Converted++
			t.Before += res.Before
			t.After += res.After
		default:
			t.Skipped++
			return nil
		}
		if each != nil {
			return each(res, err)
		}
		return nil
	})
	if err != nil {
		return t, fmt.Errorf("blob: dedup: %w", err)
	}
	return t, nil
}
