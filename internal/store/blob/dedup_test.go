package blob

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/klauspost/compress/zstd"
)

// chunkFiles lists the chunk files under root.
func chunkFiles(t *testing.T, root string) map[string]int64 {
	t.Helper()
	out := map[string]int64{}
	filepath.WalkDir(filepath.Join(root, chunksDir), func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			st, _ := d.Info()
			out[filepath.Base(p)] = st.Size()
		}
		return nil
	})
	return out
}

func cutAll(p []byte) (chunks [][]byte) {
	for len(p) > 0 {
		n := cutPoint(p)
		chunks = append(chunks, p[:n])
		p = p[n:]
	}
	return chunks
}

// The same bytes are cut the same way wherever they sit, which is what lets
// a file repeated at another offset of another tar share its chunks.
func TestCutPointsFollowContent(t *testing.T) {
	data := textBytes(1, 24<<20)
	seen := map[string]bool{}
	for _, c := range cutAll(data) {
		if len(c) > cdcMax {
			t.Fatalf("a chunk of %d bytes", len(c))
		}
		seen[string(c)] = true
	}
	shifted := append(textBytes(2, 12345), data...)
	var shared int
	for _, c := range cutAll(shifted) {
		if seen[string(c)] {
			shared += len(c)
		}
	}
	if shared < len(data)*9/10 {
		t.Fatalf("shifted by 12,345 bytes, %d of %d bytes are in chunks seen before", shared, len(data))
	}
	// The streaming chunker cuts exactly as cutPoint does.
	ch := newChunker(bytes.NewReader(data), make([]byte, cdcMax))
	want := cutAll(data)
	for i := 0; ; i++ {
		c, err := ch.next()
		if err != nil {
			if i != len(want) {
				t.Fatalf("%d chunks streamed, %d cut", i, len(want))
			}
			break
		}
		if !bytes.Equal(c, want[i]) {
			t.Fatalf("chunk %d differs", i)
		}
	}
}

// A blob repeated inside another, at another offset, costs only the chunks
// around it; both read back whole, by range, and verify.
func TestPutDeduplicates(t *testing.T) {
	s := open(t, Options{})
	a := textBytes(3, 12<<20)
	ha := put(t, s, a)
	if _, info := readAll(t, s, ha); !info.Deduplicated() || info.Chunks < 4 {
		t.Fatalf("Info %+v: want a deduplicated blob", info)
	}
	before := chunkFiles(t, s.Root())
	b := append(append(textBytes(4, 333), a...), textBytes(5, 1000)...)
	hb := put(t, s, b)
	after := chunkFiles(t, s.Root())
	if added := len(after) - len(before); added > 3 {
		t.Fatalf("the second blob added %d chunks; only those around the repeat should be new", added)
	}
	for h, data := range map[Hash][]byte{ha: a, hb: b} {
		got, _ := readAll(t, s, h)
		if !bytes.Equal(got, data) {
			t.Fatal("content differs")
		}
		if err := s.Verify(ctx, h); err != nil {
			t.Fatal(err)
		}
		r := rand.New(rand.NewPCG(9, 9))
		for range 40 {
			off, n := r.Int64N(int64(len(data))+10), r.Int64N(3<<20)
			got, _, err := s.ReadRange(ctx, h, off, n)
			if err != nil {
				t.Fatal(err)
			}
			end := min(off+n, int64(len(data)))
			if off >= int64(len(data)) {
				end = off
			}
			if !bytes.Equal(got, data[min(off, int64(len(data))):end]) {
				t.Fatalf("range %d+%d differs", off, n)
			}
		}
	}
	// The same content again stores nothing new.
	put(t, s, b)
	if again := chunkFiles(t, s.Root()); len(again) != len(after) {
		t.Fatalf("%d chunks after storing the same blob again, %d before", len(again), len(after))
	}
	if left := tmpEntries(t, s.Root()); len(left) != 0 {
		t.Fatalf("temporaries left: %v", left)
	}
}

// Content of one chunk stays one self-contained file that plain zstd reads.
func TestPutOneChunkStaysFlat(t *testing.T) {
	s := open(t, Options{})
	data := textBytes(6, cdcMin)
	h := put(t, s, data)
	if _, info := readAll(t, s, h); info.Deduplicated() {
		t.Fatalf("Info %+v: want a self-contained file", info)
	}
	raw, _ := os.ReadFile(blobPath(s.Root(), h))
	dec, _ := zstd.NewReader(nil)
	defer dec.Close()
	got, err := dec.DecodeAll(raw, nil)
	if err != nil || !bytes.Equal(got, data) {
		t.Fatalf("zstd -d of the file: %v", err)
	}
	if n := len(chunkFiles(t, s.Root())); n != 0 {
		t.Fatalf("%d chunk files for a one-chunk blob", n)
	}
	put(t, s, nil) // an empty blob too
}

// An existing self-contained blob is converted in place: same hash, same
// content, same modification time; a second pass skips it.
func TestDedupConverts(t *testing.T) {
	s := open(t, Options{})
	s.flat = true
	a, small := textBytes(7, 9<<20), textBytes(8, 1000)
	h, hs := put(t, s, a), put(t, s, small)
	s.flat = false
	old := time.Now().Add(-48 * time.Hour).Truncate(time.Second)
	os.Chtimes(blobPath(s.Root(), h), old, old)

	tot, err := s.DedupAll(ctx, nil)
	if err != nil || tot.Converted != 1 || tot.Skipped != 1 || len(tot.Failed) != 0 || tot.Before == 0 || tot.After == 0 {
		t.Fatalf("DedupAll %+v, %v", tot, err)
	}
	// How long a blob took reaches the caller: the daemon rests that long.
	if res, err := s.Dedup(ctx, hs); err != nil || res.Took <= 0 {
		t.Fatalf("Dedup took %v, %v", res.Took, err)
	}
	got, info := readAll(t, s, h)
	if !bytes.Equal(got, a) || !info.Deduplicated() || !info.ModTime.Equal(old) {
		t.Fatalf("after conversion: same content %v, Info %+v", bytes.Equal(got, a), info)
	}
	if err := s.Verify(ctx, h); err != nil {
		t.Fatal(err)
	}
	if res, err := s.Dedup(ctx, h); err != nil || res.Converted || res.Skipped != "already deduplicated" {
		t.Fatalf("second Dedup %+v, %v", res, err)
	}
	if res, err := s.Dedup(ctx, hs); err != nil || res.Skipped != "one chunk" {
		t.Fatalf("Dedup of a small blob %+v, %v", res, err)
	}
}

// A blob changed between its read and the swap is left as it is.
func TestDedupLeavesAChangedBlob(t *testing.T) {
	s := open(t, Options{})
	s.flat = true
	h := put(t, s, textBytes(9, 6<<20))
	s.flat = false
	path := blobPath(s.Root(), h)
	s.hook = func(stage string) error {
		later := time.Now().Add(time.Hour)
		return os.Chtimes(path, later, later)
	}
	res, err := s.Dedup(ctx, h)
	if err != nil || res.Converted || res.Skipped != "changed meanwhile" {
		t.Fatalf("Dedup %+v, %v", res, err)
	}
	if _, info := readAll(t, s, h); info.Deduplicated() {
		t.Fatal("the blob was replaced")
	}
	if left := tmpEntries(t, s.Root()); len(left) != 0 {
		t.Fatalf("temporaries left: %v", left)
	}
}

// A missing or damaged chunk makes the blob corrupt, never wrong bytes.
func TestMissingChunkIsCorrupt(t *testing.T) {
	s := open(t, Options{})
	data := textBytes(10, 6<<20)
	h := put(t, s, data)
	var victim string
	for name := range chunkFiles(t, s.Root()) {
		victim = name
		break
	}
	p := filepath.Join(s.Root(), chunksDir, victim[:2], victim[2:4], victim)
	raw, _ := os.ReadFile(p)
	other := append([]byte(nil), raw...)
	other[len(other)/2] ^= 0xff
	os.WriteFile(p, other, 0o644)
	if err := s.Verify(ctx, h); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("damaged chunk: Verify %v", err)
	}
	os.Remove(p)
	if err := s.Verify(ctx, h); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("missing chunk: Verify %v", err)
	}
	rep, err := s.Check(ctx)
	if err != nil || len(rep.Corrupt) != 1 {
		t.Fatalf("Check %+v, %v", rep, err)
	}
}

// Archiving a deduplicated blob gives the archive its own chunks; the live
// chunks only it listed are swept, those another live blob lists stay.
func TestArchiveDeduplicated(t *testing.T) {
	s := twoTiers(t, 0)
	now := time.Now()
	a := textBytes(11, 10<<20)
	b := append(textBytes(12, 777), a...)
	ha, hb := put(t, s, a), put(t, s, b)
	age(t, s, ha, now, 72*time.Hour)

	rep, err := s.ArchiveOlderThan(ctx, 24*time.Hour, now)
	if err != nil || rep.Moved != 1 || len(rep.Failed) != 0 {
		t.Fatalf("archive %+v, %v", rep, err)
	}
	if exists(blobPath(s.Root(), ha)) || !exists(blobPath(s.ArchiveRoot(), ha)) {
		t.Fatal("the blob did not move")
	}
	if len(chunkFiles(t, s.ArchiveRoot())) == 0 {
		t.Fatal("the archive has no chunks")
	}
	got, info := readAll(t, s, ha)
	if !bytes.Equal(got, a) || info.Tier != TierArchive || !info.Deduplicated() {
		t.Fatalf("archived blob: same %v, Info %+v", bytes.Equal(got, a), info)
	}
	// What is left on the live tier is exactly what b lists.
	bf, err := openBlobFile(s.Root(), blobPath(s.Root(), hb), hb, TierLive)
	if err != nil {
		t.Fatal(err)
	}
	bf.f.Close()
	listed := map[string]bool{}
	for _, c := range bf.ix.refs {
		listed[c.name()+blobExt] = true
	}
	live := chunkFiles(t, s.Root())
	for name := range live {
		if !listed[name] {
			t.Fatalf("live chunk %s is listed by no live blob", name)
		}
	}
	if len(live) != len(listed) || rep.ChunksFreed == 0 {
		t.Fatalf("%d live chunks for %d listed; %d freed", len(live), len(listed), rep.ChunksFreed)
	}
	for _, h := range []Hash{ha, hb} {
		if err := s.Verify(ctx, h); err != nil {
			t.Fatal(err)
		}
	}
}

// A sweep removes an unlisted chunk older than its start and spares one
// written or reused since.
func TestSweepSparesRecentChunks(t *testing.T) {
	s := open(t, Options{})
	var paths []string
	for i, at := range []time.Time{time.Now().Add(-time.Hour), time.Now().Add(time.Hour)} {
		data := textBytes(uint64(20+i), 1000)
		c := chunkRef{sum: sha256Sum(data), n: int64(len(data))}
		if _, _, err := s.putChunk(s.Root(), c, data, nil); err != nil {
			t.Fatal(err)
		}
		p := chunkPath(s.Root(), c)
		os.Chtimes(p, at, at)
		paths = append(paths, p)
	}
	rep, err := s.SweepChunks(ctx)
	if err != nil || rep.Removed != 1 || exists(paths[0]) || !exists(paths[1]) {
		t.Fatalf("sweep %+v, %v; old there %v, recent there %v", rep, err, exists(paths[0]), exists(paths[1]))
	}
}

func sha256Sum(b []byte) [32]byte { return sha256.Sum256(b) }
