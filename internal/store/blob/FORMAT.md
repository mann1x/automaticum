# Blob file format, versions 1 and 2

This is the on-disk format of one blob in `internal/store/blob`. The code in
`format.go` implements it; this file is the reference.

## Where a blob lives

```
<root>/blobs/<h[0:2]>/<h[2:4]>/<h>.zst      a blob
<root>/chunks/<c[0:2]>/<c[2:4]>/<c>.zst     a chunk of deduplicated blobs (version 2)
<root>/tmp/<prefix>-<16 hex>.tmp            a file being written
```

`h` is the lowercase hex sha256 of the blob's **uncompressed** content, 64
characters. The layout is the same on the live root and on the archive root.
A file appears under `blobs/` only by a rename of a complete, fsynced file
from `tmp/` on the same root, so everything under `blobs/` is complete.
Everything under `tmp/` is disposable and is removed when the store is opened.

## File layout

```
+---------+---------+-- ... --+-----------+----------------------------+
| frame 0 | frame 1 |         | frame N-1 | index (zstd skippable frame)|
+---------+---------+-- ... --+-----------+----------------------------+
```

All integers are little-endian.

### Data frames

The content is cut into chunks of `chunk_size` uncompressed bytes; the last
chunk holds the remainder (1 to `chunk_size` bytes). Each chunk is compressed
on its own into one standard zstd frame (RFC 8878) carrying its content size
and the zstd content checksum. Frames do not share history or a dictionary, so
any frame can be decompressed alone.

- `N = ceil(total_len / chunk_size)`, except that an empty blob has `N = 1`:
  a single frame with empty content.
- Frame `i` holds the bytes `[i * chunk_size, min((i + 1) * chunk_size, total_len))`.
- Frames follow each other with nothing in between; frame 0 starts at offset 0.

### Index

The index is one zstd skippable frame at the end of the file. zstd decoders
skip it, so `zstd -d` on the file yields exactly the content.

| offset in frame | size | field |
|---|---|---|
| 0 | 4 | skippable-frame magic `0x184D2A5B` (bytes `5B 2A 4D 18`) |
| 4 | 4 | payload size in bytes, `12 * N + 32` |
| 8 | 12 * N | entries, one per data frame, in order |
| 8 + 12 * N | 32 | footer |

Entry `i` (12 bytes):

| offset | size | field |
|---|---|---|
| 0 | 8 | `offset`: position of frame `i` from the start of the file |
| 8 | 4 | `crc`: CRC-32C (Castagnoli) of the **uncompressed** bytes of chunk `i` |

Footer (32 bytes, the last 32 bytes of the file):

| offset | size | field |
|---|---|---|
| 0 | 4 | `version` = 1 |
| 4 | 4 | `chunk_size`, 1 to 2^30 |
| 8 | 8 | `total_len`: uncompressed length of the blob |
| 16 | 4 | `frame_count` = N |
| 20 | 4 | `index_crc`: CRC-32C of all entries followed by footer bytes 0 to 19 |
| 24 | 8 | magic, ASCII `AMBLOBIX` |

The compressed length of frame `i` is `offset[i + 1] - offset[i]`, where
`offset[N]` is the start of the index, `file_size - (8 + 12 * N + 32)`.

## Reading

1. Read the last 32 bytes. Require the magic and `version == 1`.
2. Require `1 <= chunk_size <= 2^30` and `frame_count == N` as defined above.
3. Locate the index at `file_size - (8 + 12 * N + 32)`; require the
   skippable-frame magic, the payload size, and `index_crc`.
4. Require `offset[0] == 0`, offsets strictly increasing, and all of them
   before the start of the index.
5. To read uncompressed bytes `[a, b)`: decompress frames `a / chunk_size` to
   `(b - 1) / chunk_size`. For each, require that it decodes to exactly its
   expected length and that the CRC-32C of the result equals the entry's `crc`.

Any failed requirement means the file is corrupt. A reader must not return
bytes from a frame that failed step 5.

## What protects what

- Truncation at any point removes or damages the footer: step 1 fails.
- A changed bit in the index fails the magic, size, or `index_crc` check.
- A changed bit in a data frame fails zstd decoding, the zstd checksum, or the
  entry's `crc` when that frame is read, unless the frame still decodes to the
  same bytes. Other frames stay readable.
- The file name is the sha256 of the whole content; a full verification
  decompresses every frame and compares.

## Deduplicated blobs (version 2, D166)

A blob whose content is longer than one chunk is stored deduplicated: its
content is cut into content-defined chunks (FastCDC with normalized
chunking; about 1 MiB on average, 256 KiB at least, 8 MiB at most), every
chunk is stored once per tier, and the blob file lists them. The blob keeps
its hash `h`, the sha256 of the whole uncompressed content, so nothing that
refers to it changes when it is converted.

A **chunk** `c` is named by the lowercase hex sha256 of its uncompressed
bytes and stored as `<root>/chunks/<c[0:2]>/<c[2:4]>/<c>.zst`: one standard
zstd frame with its content size and content checksum. `zstd -d` on a chunk
file yields the chunk.

The **blob file** is one zstd skippable frame and nothing else:

| offset | size | field |
|---|---|---|
| 0 | 4 | `0x184D2A5B`, little endian |
| 4 | 4 | payload size: `36 * n + 32` |
| 8 + 36·i | 32 | chunk `i`: the sha256 of its uncompressed bytes |
| 40 + 36·i | 4 | chunk `i`: its uncompressed length, 1 or more |
| then | 4 | `version` = 2 |
| | 4 | the longest chunk's length |
| | 8 | `total_len`: uncompressed length of the blob, the sum of the chunk lengths |
| | 4 | `n`: number of chunks, 1 or more |
| | 4 | CRC-32C of the entries and the 20 footer bytes before it |
| | 8 | `AMBLOBIX` |

The footer has the layout and position of version 1, so a reader finds the
version the same way. Chunk `i` covers the uncompressed bytes from the sum of
the lengths before it. Reading a chunk checks its length and its sha256; a
chunk missing or wrong makes the blob corrupt (never wrong bytes).

- **Tiers.** A blob's chunks are on the tier of its file: an archived blob
  reads only the archive's chunk store, which holds its own copy of every
  chunk an archived blob lists. Each tier is a self-contained store,
  deduplicated within itself.
- **Writing.** Every chunk is written to a temporary, fsynced and renamed
  before the blob file that lists it is, so a blob file never names a chunk
  that is not there. Content of one chunk, which could share nothing a whole
  blob does not, stays a version 1 file.
- **Converting.** A version 1 blob is rewritten as version 2 under the same
  name only after the new file reads back to its hash; it keeps its
  modification time (the archive's age).
- **Sweeping.** Chunks are removed only by a sweep, after an archive pass and
  when the daemon starts: a live chunk no live blob lists, last written or
  reused before the sweep began, is removed. A write reusing a chunk gives it
  a new modification time under the chunk's lock, so a sweep never takes a
  chunk from under a write.
- The chunking parameters are not part of the format: a reader needs only the
  list. Changing them changes only how well new blobs share.

## Compatibility

- `zstd -d` and `zstd -t` accept the file. For a version 2 file they yield
  nothing (the file is one skippable frame); `automaticum store cat <h>`
  reads any blob.
- The index is not the "zstd seekable format" of the zstd contrib directory
  and uses a different skippable magic nibble (`B`, not `E`), so tools for
  that format do not mistake one for the other.
- A reader meeting a `version` it does not know must refuse the file. A new
  version may change the entry or footer layout; the last 8 bytes (magic) and
  the position of `version` (32 bytes before the end) stay fixed.
