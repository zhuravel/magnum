package app

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	// LogRepeatWindow is the window a message's warnings are counted in.
	LogRepeatWindow = time.Hour
	// logRepeatLimit is how many within it are reported: one cause wrote
	// 1,648 warnings in three days, 23 an hour, and nobody saw it.
	logRepeatLimit = 20
	// logRepeatEvery is the shortest time between two reports of a message.
	logRepeatEvery = 24 * time.Hour
	// logRepeatMessages bounds the messages kept, logRepeatRunes a line.
	logRepeatMessages = 1000
	logRepeatRunes    = 80
)

// LogRepeat is one message the daemon's log took again and again: its first
// 80 characters, redacted, and how often it came within LogRepeatWindow.
type LogRepeat struct {
	Line  string
	Count int
}

// LogRepeats counts, in memory, the warnings and errors of the daemon's log
// by message. It only counts: a log call can come from inside a write to the
// registry, so the engine's tick takes the reports (Take) and writes them.
type LogRepeats struct {
	mu   sync.Mutex
	seen map[string]*logCount
}

// logCount is one message: its window's start and count, and its last report.
type logCount struct {
	since, said time.Time
	n           int
}

// NewLogRepeats returns a counter that has seen nothing.
func NewLogRepeats() *LogRepeats { return &LogRepeats{seen: map[string]*logCount{}} }

// Handler is inner with its records counted.
func (c *LogRepeats) Handler(inner slog.Handler) slog.Handler { return repeatHandler{inner, c} }

type repeatHandler struct {
	slog.Handler
	c *LogRepeats
}

// Handle implements slog.Handler.
func (h repeatHandler) Handle(ctx context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn && fixedMessage(r) {
		h.c.count(r.Message, time.Now())
	}
	return h.Handler.Handle(ctx, r)
}

// WithAttrs implements slog.Handler.
func (h repeatHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	return repeatHandler{h.Handler.WithAttrs(attrs), h.c}
}

// WithGroup implements slog.Handler.
func (h repeatHandler) WithGroup(name string) slog.Handler {
	return repeatHandler{h.Handler.WithGroup(name), h.c}
}

// fixedMessage reports whether r's message is one of magnum's own fixed
// sentences. A record with a source (Printf) is a formatted line, which can
// hold a command and its paths; one with a kind mirrors an audit event,
// which internal/incidents counts from the registry.
func fixedMessage(r slog.Record) bool {
	fixed := true
	r.Attrs(func(a slog.Attr) bool {
		fixed = a.Key != "src" && a.Key != "kind"
		return fixed
	})
	return fixed
}

func (c *LogRepeats) count(msg string, now time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.seen[msg]
	if m == nil {
		if len(c.seen) >= logRepeatMessages {
			return // Take makes room as the windows end
		}
		m = &logCount{since: now}
		c.seen[msg] = m
	}
	if m.n == 0 {
		m.since = now
	}
	// A window that ended waits for Take with its count as it was.
	if now.Sub(m.since) < LogRepeatWindow {
		m.n++
	}
}

// Take returns the messages whose window ended with logRepeatLimit records
// or more, each at most once in 24 hours, and starts their count again.
func (c *LogRepeats) Take() []LogRepeat {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []LogRepeat
	now := time.Now()
	for msg, m := range c.seen {
		if now.Sub(m.since) < LogRepeatWindow {
			continue
		}
		quiet := m.said.IsZero() || now.Sub(m.said) >= logRepeatEvery
		if m.n >= logRepeatLimit && quiet {
			out = append(out, LogRepeat{Line: textx.Clip(execx.Redact(msg), logRepeatRunes), Count: m.n})
			m.said, quiet = now, false
		}
		if m.n = 0; quiet {
			delete(c.seen, msg)
		}
	}
	return out
}
