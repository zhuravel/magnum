package alertspool

import (
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"slices"
	"sync"
)

// ErrNotPruned marks Write's error when the record is in place and only
// the prune after it failed: the record counts as written.
var ErrNotPruned = errors.New("old records not pruned")

// Failing is the warning state of a spool write that is made again and
// again while it fails: the heartbeat and a count each tick, the prune at
// each record. A write that keeps failing is warned once, not once per
// try: Log warns when the writes start failing and when their failure
// changes kind, and says once when they work again. The kind is the error
// without the names of its files (an *fs.PathError's or *os.LinkError's Op
// and Err), since each try names a new temporary file. The zero value has
// not failed; it is safe for concurrent use.
type Failing struct {
	mu   sync.Mutex
	kind string // the failure's kind, "" while the writes work
}

// Log takes err, the outcome of one try, and logs on log: failed (with err
// and attrs) when err starts a failure or changes its kind, again (with
// attrs) when err is nil after a failure, nothing otherwise. It reports
// whether err is set.
func (f *Failing) Log(log *slog.Logger, err error, failed, again string, attrs ...any) bool {
	kind := failureKind(err)
	f.mu.Lock()
	prev := f.kind
	f.kind = kind
	f.mu.Unlock()
	switch {
	case kind != "" && kind != prev:
		log.Warn(failed, append(slices.Clip(attrs), "err", err)...)
	case kind == "" && prev != "":
		log.Info(again, attrs...)
	}
	return err != nil
}

// failureKind is err without the names of the files it is about, "" for
// none.
func failureKind(err error) string {
	if err == nil {
		return ""
	}
	if pe, ok := errors.AsType[*fs.PathError](err); ok && pe.Err != nil {
		return pe.Op + ": " + pe.Err.Error()
	}
	if le, ok := errors.AsType[*os.LinkError](err); ok && le.Err != nil {
		return le.Op + ": " + le.Err.Error()
	}
	return err.Error()
}

// WriteLogged is Write, its error the write's alone: nil once the record is
// in place, whether the prune after it worked or not. A prune that failed
// (ErrNotPruned) is logged on log once for every writer of s until a prune
// works again (Failing), since every record prunes.
func (s *Spool) WriteLogged(log *slog.Logger, r Record) error { return s.writeLogged(log, r, nil) }

// writeLogged is WriteLogged of a record that about runs before (write).
func (s *Spool) writeLogged(log *slog.Logger, r Record, about func(n int64, r Record)) error {
	if !s.On() {
		return nil
	}
	err := s.write(r, about)
	if err != nil && !errors.Is(err, ErrNotPruned) {
		return err // nothing written, nothing pruned
	}
	s.pruning.Log(log, err, "alert spool: old records not pruned", "alert spool: old records pruned again")
	return nil
}
