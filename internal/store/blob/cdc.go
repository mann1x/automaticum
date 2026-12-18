package blob

import "io"

// Content-defined chunking (FastCDC with normalized chunking) for the
// deduplicated form of a blob (FORMAT.md, "Deduplicated blobs"; D166). A cut
// point depends only on the bytes around it, so the same run of bytes is cut
// the same way wherever it sits in a blob: a file repeated at another offset
// of another tar comes out as the same chunks.
//
// The parameters were measured on 640 blobs of a lane host (2026-12-18): an
// average of 1 MiB stored less than 64 KiB or 8 KiB once the unique chunks
// were compressed, with far fewer files. They are not part of the format: a
// deduplicated blob lists its chunks and their lengths, so a reader never
// needs them, and changing them only changes how well new blobs share.
const (
	cdcAvg = 1 << 20
	cdcMin = cdcAvg / 4
	cdcMax = cdcAvg * 8
	// cdcBits is log2(cdcAvg). Before the average a cut needs two more
	// zero bits than the average would, after it two fewer, which keeps
	// chunk sizes close to the average.
	cdcBits = 20
)

var (
	cdcMaskSmall = (uint64(1)<<(cdcBits+2) - 1) << 16
	cdcMaskLarge = (uint64(1)<<(cdcBits-2) - 1) << 16
	gear         = gearTable()
)

// gearTable is 256 pseudo-random words from splitmix64, seeded with
// "automati": fixed, so cut points are the same on every build.
func gearTable() (t [256]uint64) {
	x := uint64(0x6175746f6d617469)
	for i := range t {
		x += 0x9e3779b97f4a7c15
		z := x
		z = (z ^ (z >> 30)) * 0xbf58476d1ce4e5b9
		z = (z ^ (z >> 27)) * 0x94d049bb133111eb
		t[i] = z ^ (z >> 31)
	}
	return t
}

// cutPoint is the length of the chunk that starts p: at least cdcMin bytes
// unless p is shorter, at most cdcMax.
func cutPoint(p []byte) int {
	n := len(p)
	if n <= cdcMin {
		return n
	}
	if n > cdcMax {
		n = cdcMax
	}
	var h uint64
	i := cdcMin
	for ; i < n && i < cdcAvg; i++ {
		h = (h << 1) + gear[p[i]]
		if h&cdcMaskSmall == 0 {
			return i + 1
		}
	}
	for ; i < n; i++ {
		h = (h << 1) + gear[p[i]]
		if h&cdcMaskLarge == 0 {
			return i + 1
		}
	}
	return n
}

// chunker cuts a stream into content-defined chunks.
type chunker struct {
	r          io.Reader
	buf        []byte // cdcMax bytes
	start, end int    // the undelivered bytes are buf[start:end]
	eof        bool
}

func newChunker(r io.Reader, buf []byte) *chunker {
	return &chunker{r: r, buf: buf[:cdcMax]}
}

// next returns the next chunk, valid until the following call, or io.EOF
// after the last. A read error other than io.EOF is returned as it is.
func (c *chunker) next() ([]byte, error) {
	if c.end-c.start < cdcMax && !c.eof {
		c.end = copy(c.buf, c.buf[c.start:c.end])
		c.start = 0
		for c.end < len(c.buf) {
			m, err := c.r.Read(c.buf[c.end:])
			c.end += m
			if err == io.EOF {
				c.eof = true
				break
			}
			if err != nil {
				return nil, err
			}
		}
	}
	if c.start == c.end {
		return nil, io.EOF
	}
	n := cutPoint(c.buf[c.start:c.end])
	out := c.buf[c.start : c.start+n]
	c.start += n
	return out, nil
}
