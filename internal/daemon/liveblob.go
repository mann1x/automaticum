package daemon

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
)

// PartialHeader marks a blob served from a run in flight: what it has so
// far, not the whole run's.
const PartialHeader = "X-Automaticum-Partial"

// serveLiveBlob serves the wire capture or the event stream of a run in
// flight, which reach the store only when the run ends: the wire as the
// runner has written it so far, complete lines only, and the events as the
// daemon holds them. It says whether it answered; a run not in flight, a
// named blob or another kind is left to the store.
func (d *Daemon) serveLiveBlob(w http.ResponseWriter, id, kind, name string) bool {
	if name != "" || (kind != "wire" && kind != "events") {
		return false
	}
	f := d.flight(id)
	if f == nil {
		return false
	}
	if kind == "events" {
		f.mu.Lock()
		lines, first := append([][]byte(nil), f.lines...), f.first
		f.mu.Unlock()
		note := "in flight: the events so far"
		if first > 0 {
			note = fmt.Sprintf("in flight: the events so far, without the first %d lines, no longer held", first)
		}
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set(PartialHeader, note)
		for _, l := range lines {
			w.Write(l)
			w.Write([]byte{'\n'})
		}
		return true
	}
	if d.RunsDir == "" {
		fail(w, http.StatusNotFound, "run %s is in flight and this daemon keeps no run directory, so its wire capture is read when it ends", id)
		return true
	}
	file, err := os.Open(filepath.Join(d.RunsDir, id, "out", "wire.jsonl"))
	if errors.Is(err, fs.ErrNotExist) {
		fail(w, http.StatusNotFound, "run %s is in flight and has sent no model request yet", id)
		return true
	}
	if err != nil {
		fail(w, http.StatusInternalServerError, "%v", err)
		return true
	}
	defer file.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set(PartialHeader, "in flight: the requests answered so far")
	copyLines(w, file)
	return true
}

// copyLines copies the complete lines of r: a last line still being
// written, without its newline, is left out.
func copyLines(w io.Writer, r io.Reader) {
	br := bufio.NewReaderSize(r, 1<<20)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			return
		}
		if _, err := w.Write(line); err != nil {
			return
		}
	}
}
