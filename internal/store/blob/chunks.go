package blob

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"time"

	"github.com/klauspost/compress/zstd"
)

// Deduplicated blobs (FORMAT.md, "Deduplicated blobs"; D166). The blob file
// is an index of the chunks its content is cut into, each chunk stored once
// per tier under <root>/chunks, named by the sha256 of its uncompressed bytes
// and compressed as one standard zstd frame. The blob keeps its hash, the
// sha256 of the whole content, so no reference to it changes.
const (
	refsVersion  uint32 = 2
	refEntryLen         = 36 // sha256 + uint32 length
	chunksDir           = "chunks"
	maxRefChunks        = (math.MaxUint32 - footerLen) / refEntryLen
)

// chunkRef is one chunk of a deduplicated blob.
type chunkRef struct {
	sum [32]byte
	n   int64
}

func (c chunkRef) name() string { return hex.EncodeToString(c.sum[:]) }

// chunkPath is where chunk c lives under root.
func chunkPath(root string, c chunkRef) string {
	hs := c.name()
	return filepath.Join(root, chunksDir, hs[:2], hs[2:4], hs+blobExt)
}

// appendRefIndex appends the whole file of a deduplicated blob: one
// skippable frame with the chunk list and the footer every blob file ends
// with, at version 2.
func appendRefIndex(dst []byte, total int64, refs []chunkRef) []byte {
	var longest int64
	dst = binary.LittleEndian.AppendUint32(dst, skippableMagic)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(refs)*refEntryLen+footerLen))
	start := len(dst)
	for _, c := range refs {
		dst = append(dst, c.sum[:]...)
		dst = binary.LittleEndian.AppendUint32(dst, uint32(c.n))
		longest = max(longest, c.n)
	}
	dst = binary.LittleEndian.AppendUint32(dst, refsVersion)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(longest))
	dst = binary.LittleEndian.AppendUint64(dst, uint64(total))
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(refs)))
	dst = binary.LittleEndian.AppendUint32(dst, crc32.Checksum(dst[start:], castagnoli))
	return append(dst, footerMagic[:]...)
}

// readRefIndex reads the index of a version 2 file, whose footer readIndex
// has found at the end of tail.
func readRefIndex(r io.ReaderAt, size int64, tail []byte) (*index, error) {
	foot := tail[len(tail)-footerLen:]
	longest := int64(binary.LittleEndian.Uint32(foot[4:8]))
	utotal := binary.LittleEndian.Uint64(foot[8:16])
	n := int64(binary.LittleEndian.Uint32(foot[16:20]))
	sum := binary.LittleEndian.Uint32(foot[20:24])
	if n < 1 || n > maxRefChunks {
		return nil, corruptf("deduplicated blob lists %d chunks", n)
	}
	if longest < 1 || longest > MaxChunkSize || utotal > math.MaxInt64 {
		return nil, corruptf("deduplicated blob: longest chunk %d or length %d out of range", longest, utotal)
	}
	skipLen := skipHeaderLen + n*refEntryLen + footerLen
	if size != skipLen {
		return nil, corruptf("deduplicated blob of %d chunks is %d bytes, want %d", n, size, skipLen)
	}
	skip := tail
	if skipLen <= int64(len(tail)) {
		skip = tail[int64(len(tail))-skipLen:]
	} else {
		skip = make([]byte, skipLen)
		if err := readFullAt(r, skip, 0); err != nil {
			return nil, fmt.Errorf("read index: %w", err)
		}
	}
	if m := binary.LittleEndian.Uint32(skip[0:4]); m != skippableMagic {
		return nil, corruptf("bad index frame magic %#x", m)
	}
	if l := int64(binary.LittleEndian.Uint32(skip[4:8])); l != skipLen-skipHeaderLen {
		return nil, corruptf("index frame size %d, want %d", l, skipLen-skipHeaderLen)
	}
	if got := crc32.Checksum(skip[skipHeaderLen:len(skip)-12], castagnoli); got != sum {
		return nil, corruptf("index checksum mismatch")
	}
	ix := &index{chunkSize: longest, total: int64(utotal), refs: make([]chunkRef, n), starts: make([]int64, n+1)}
	ent := skip[skipHeaderLen:]
	var pos int64
	for i := int64(0); i < n; i++ {
		e := ent[i*refEntryLen:]
		c := chunkRef{sum: [32]byte(e[:32]), n: int64(binary.LittleEndian.Uint32(e[32:36]))}
		if c.n < 1 || c.n > longest {
			return nil, corruptf("chunk %d is %d bytes, the longest is %d", i, c.n, longest)
		}
		ix.refs[i], ix.starts[i] = c, pos
		pos += c.n
	}
	if pos != ix.total {
		return nil, corruptf("chunks add up to %d bytes, the blob is %d", pos, ix.total)
	}
	ix.starts[n] = pos
	return ix, nil
}

// readRefChunk reads chunk c from root's chunk store. The bytes come back
// only if they are c's length and hash to its name.
func readRefChunk(dec *zstd.Decoder, root string, c chunkRef, comp, dst []byte) (chunk, compOut, dstOut []byte, err error) {
	p := chunkPath(root, c)
	f, err := os.Open(p)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, comp, dst, corruptf("chunk %s is missing from %s", c.name(), filepath.Join(root, chunksDir))
		}
		return nil, comp, dst, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return nil, comp, dst, err
	}
	if clen := st.Size(); clen > c.n+c.n/8+1024 {
		return nil, comp, dst, corruptf("chunk %s is %d bytes compressed for %d", c.name(), clen, c.n)
	}
	if int64(cap(comp)) < st.Size() {
		comp = make([]byte, st.Size())
	}
	comp = comp[:st.Size()]
	if err := readFullAt(f, comp, 0); err != nil {
		return nil, comp, dst, fmt.Errorf("read chunk %s: %w", c.name(), err)
	}
	if int64(cap(dst)) < c.n {
		dst = make([]byte, 0, c.n)
	}
	out, derr := dec.DecodeAll(comp, dst[:0:c.n])
	if derr != nil {
		return nil, comp, dst, corruptf("chunk %s: %v", c.name(), derr)
	}
	if int64(len(out)) != c.n || sha256.Sum256(out) != c.sum {
		return nil, comp, dst, corruptf("chunk %s does not hold its content", c.name())
	}
	return out, comp, dst, nil
}

// putChunk makes sure root's chunk store holds c, whose bytes are data, and
// returns the compressed bytes it wrote (0 when the chunk was there). A chunk
// already there gets a new modification time under its lock, so a sweep
// that started before cannot take it (sweepChunks).
func (s *Store) putChunk(root string, c chunkRef, data []byte, comp []byte) (int64, []byte, error) {
	p := chunkPath(root, c)
	mu := s.lock(Hash(c.name()))
	mu.Lock()
	now := time.Now()
	there := os.Chtimes(p, now, now) == nil
	mu.Unlock()
	if there {
		return 0, comp, nil
	}
	tmp, f, err := s.createTemp(filepath.Join(root, tmpDir), "chunk")
	if err != nil {
		return 0, comp, fmt.Errorf("create temporary: %w", err)
	}
	renamed := false
	defer func() {
		_ = f.Close()
		if !renamed {
			_ = os.Remove(tmp)
		}
		s.untrack(tmp)
	}()
	comp = s.enc.EncodeAll(data, comp[:0])
	if _, err := f.Write(comp); err != nil {
		return 0, comp, fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		return 0, comp, fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return 0, comp, fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := mkdirBlobDir(p); err != nil {
		return 0, comp, err
	}
	mu.Lock()
	err = os.Rename(tmp, p)
	mu.Unlock()
	if err != nil {
		return 0, comp, fmt.Errorf("rename chunk into place: %w", err)
	}
	renamed = true
	syncDir(filepath.Dir(p))
	return int64(len(comp)), comp, nil
}

// refsWritten is a deduplicated blob written to a temporary index file,
// its chunks already durable in the live chunk store.
type refsWritten struct {
	tmp      string
	h        Hash
	total    int64
	chunks   int
	newBytes int64 // compressed bytes of the chunks this write added
}

// writeRefs cuts the rest of ch, after the chunks in head, into the live
// chunk store and writes the blob's index to a temporary file, fsynced.
// Every chunk is durable before the index exists. The caller renames the
// temporary into place, or removes it, and untracks it.
func (s *Store) writeRefs(ctx context.Context, head [][]byte, ch *chunker) (refsWritten, error) {
	var (
		w    refsWritten
		sum  = sha256.New()
		refs []chunkRef
		comp = s.getBuf(0)
	)
	defer func() { s.putBuf(comp) }()
	add := func(data []byte) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(refs) >= maxRefChunks {
			return fmt.Errorf("content needs more than %d chunks", maxRefChunks)
		}
		c := chunkRef{sum: sha256.Sum256(data), n: int64(len(data))}
		sum.Write(data)
		n, out, err := s.putChunk(s.live, c, data, comp)
		comp = out
		if err != nil {
			return err
		}
		w.newBytes += n
		w.total += c.n
		refs = append(refs, c)
		return nil
	}
	for _, data := range head {
		if err := add(data); err != nil {
			return w, err
		}
	}
	for {
		data, err := ch.next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return w, fmt.Errorf("read content: %w", err)
		}
		if err := add(data); err != nil {
			return w, err
		}
	}
	w.h, w.chunks = Hash(hex.EncodeToString(sum.Sum(nil))), len(refs)
	tmp, f, err := s.createTemp(filepath.Join(s.live, tmpDir), "refs")
	if err != nil {
		return w, fmt.Errorf("create temporary: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = f.Close()
			_ = os.Remove(tmp)
			s.untrack(tmp)
		}
	}()
	if _, err := f.Write(appendRefIndex(nil, w.total, refs)); err != nil {
		return w, fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := f.Sync(); err != nil {
		return w, fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := f.Close(); err != nil {
		return w, fmt.Errorf("close %s: %w", tmp, err)
	}
	ok, w.tmp = true, tmp
	return w, nil
}

// copyChunks makes sure the archive's chunk store holds every chunk of a
// live deduplicated blob, copying the compressed files that are missing; it
// returns the bytes copied. The copies are checked when the blob is
// verified on the archive.
func (s *Store) copyChunks(ctx context.Context, ix *index) (int64, error) {
	var copied int64
	for _, c := range ix.refs {
		if err := ctx.Err(); err != nil {
			return copied, err
		}
		dst := chunkPath(s.archive, c)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		n, err := s.copyFile(ctx, chunkPath(s.live, c), filepath.Join(s.archive, tmpDir), dst, "achunk")
		if err != nil {
			return copied, fmt.Errorf("chunk %s: %w", c.name(), err)
		}
		copied += n
	}
	return copied, nil
}

// copyFile copies src to dst through a fsynced temporary in tmpDir.
func (s *Store) copyFile(ctx context.Context, src, tmpDir, dst, prefix string) (int64, error) {
	in, err := os.Open(src)
	if err != nil {
		return 0, err
	}
	defer in.Close()
	tmp, out, err := s.createTemp(tmpDir, prefix)
	if err != nil {
		return 0, fmt.Errorf("create temporary: %w", err)
	}
	renamed := false
	defer func() {
		_ = out.Close()
		if !renamed {
			_ = os.Remove(tmp)
		}
		s.untrack(tmp)
	}()
	n, err := io.Copy(out, ctxReader{ctx, in})
	if err != nil {
		return 0, fmt.Errorf("copy to %s: %w", tmp, err)
	}
	if err := out.Sync(); err != nil {
		return 0, fmt.Errorf("fsync %s: %w", tmp, err)
	}
	if err := out.Close(); err != nil {
		return 0, fmt.Errorf("close %s: %w", tmp, err)
	}
	if err := mkdirBlobDir(dst); err != nil {
		return 0, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return 0, fmt.Errorf("rename into place: %w", err)
	}
	renamed = true
	syncDir(filepath.Dir(dst))
	return n, nil
}
