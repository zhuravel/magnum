package cli

// [nudge] needs_command: the nudges stay on the Mac, which has the voice and
// the notifications, while the daemons run on a server. `magnum nudge run`
// and `magnum nudge status` then read what waits on you from the command's
// stdout (an ssh to the server that runs `magnum needs --json` there) in
// place of this machine's registries. A command that gives no list leaves
// what waits on you unknown, never empty: both daemons' lists count as
// unread (nudge.Pass.Unread), so nothing new is said and the waits heard are
// kept for nudge.KeepUnread. The list also says until when the nudges are
// snoozed on that machine, where the screens' Z and `magnum nudge snooze`
// run (nudgeSnoozeThere): the nudges hold for the later of it and of this
// machine's own snooze. Its output is data from another machine: the
// nudges say and post its words as they do a PR's title, take only keys
// magnum makes, and run nothing it names (no item's goto, no click).
// DECISIONS "Development works on the server, landing stays on the Mac, and
// the nudges read the server through needs_command".

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/needyou"
)

const (
	// nudgeNeedsTimeout bounds a run of needs_command: execx sends SIGTERM
	// then and SIGKILL killGrace (5 s) later, so a hung command holds a
	// pass about 20 s at most, within its 30 s.
	nudgeNeedsTimeout = 15 * time.Second
	// nudgeNeedsMax caps needs_command's output, as nudge.json's read is
	// capped: a list is far smaller.
	nudgeNeedsMax = 4 << 20
	// nudgeKeyMax caps an item's key from needs_command: magnum's keys (a
	// task's id, a PR's, a staging env's, a blocker's) are far shorter.
	nudgeKeyMax = 512
	// nudgeSnoozeSlack is how much further ahead than nudgeMaxSnooze a
	// snooze from needs_command may end and still count: the other
	// machine's clock may run ahead of this one's.
	nudgeSnoozeSlack = 15 * time.Minute
)

// nudgeMacOnly says where the nudges run: their voice, notifications,
// screen lock and LaunchAgent are the Mac's (say, terminal-notifier, ioreg,
// launchd), so off macOS `magnum nudge install` refuses and doctor skips
// them.
const nudgeMacOnly = "the nudges run on the Mac, which has the voice and the notifications; " +
	"there, [nudge] needs_command reads what waits on you from this machine"

// nudgeNeedsError is why needs_command gave no list: its cause, which the
// loop logs once until the command answers again ("exit 255", "timeout",
// "start", "size", "json", "shape"), and its words, which name how it
// failed and never its command line or its output.
type nudgeNeedsError struct{ cause, words string }

func (e *nudgeNeedsError) Error() string { return "needs_command gave no list (" + e.words + ")" }

// nudgeNeeds is what the nudges read: the list, and, from needs_command,
// until when the nudges are snoozed on its machine (zero: they are not, or
// it is an older build, which does not say), and whether it gave a snooze
// that does not count (nudgeSnoozeThere).
type nudgeNeeds struct {
	needyou.List
	snoozed   time.Time
	oddSnooze bool
}

// nudgeNeedsNow is what waits on you at now for a pass or for `magnum nudge
// status`: from cfg's needs_command when it is set (nudgeRemoteNeeds), else
// from this machine's registries (nudgeSys.needs).
func nudgeNeedsNow(ctx context.Context, c *Context, cfg config.Nudge, run execx.Runner, now time.Time) (nudgeNeeds, error) {
	if len(cfg.NeedsCommand) == 0 {
		l, err := nudgeSys.needs(ctx, c)
		return nudgeNeeds{List: l}, err
	}
	return nudgeRemoteNeeds(ctx, run, cfg.NeedsCommand, now)
}

// nudgeRemoteNeeds runs argv, [nudge] needs_command, and reads its stdout
// as `magnum needs --json` prints the list. A command that fails, does not
// start, runs past nudgeNeedsTimeout or prints more than nudgeNeedsMax, and
// output that is not that list (nudgeNeedsList), give a *nudgeNeedsError
// and the list of no item that neither daemon's part was read of.
func nudgeRemoteNeeds(ctx context.Context, run execx.Runner, argv []string, now time.Time) (nudgeNeeds, error) {
	unknown := nudgeNeeds{List: needyou.List{At: now.UTC(), HomeUnread: true}}
	if len(argv) == 0 || argv[0] == "" {
		return unknown, &nudgeNeedsError{cause: "start", words: "[nudge] needs_command names no program"}
	}
	res, err := run.Run(ctx, execx.Cmd{Name: argv[0], Args: argv[1:], Timeout: nudgeNeedsTimeout, NoTTY: true, Quiet: true,
		Label: "nudge needs"})
	if err != nil {
		return unknown, &nudgeNeedsError{cause: nudgeRunCause(res, err), words: nudgeFailureText(res, err, nudgeNeedsTimeout)}
	}
	if res.Truncated || len(res.Stdout) > nudgeNeedsMax {
		return unknown, &nudgeNeedsError{cause: "size", words: fmt.Sprintf("its output is more than %d MiB", nudgeNeedsMax>>20)}
	}
	l, err := nudgeNeedsList(res.Stdout, now)
	if err != nil {
		return unknown, err
	}
	return l, nil
}

// nudgeSnoozeThere is until when the nudges are snoozed on needs_command's
// machine, as its list gives it in raw: zero when it gives none or one that
// is over at now. ok is false for one that does not count: no time, or one
// that ends later than any snooze `magnum nudge snooze` takes
// (nudgeMaxSnooze) would. Another machine's broken value must not silence
// the nudges for good, and it costs no list.
func nudgeSnoozeThere(raw json.RawMessage, now time.Time) (until time.Time, ok bool) {
	if len(raw) == 0 {
		return time.Time{}, true
	}
	if err := json.Unmarshal(raw, &until); err != nil || until.After(now.Add(nudgeMaxSnooze+nudgeSnoozeSlack)) {
		return time.Time{}, false
	}
	if !until.After(now) {
		return time.Time{}, true
	}
	// In UTC: JSON does not write an offset of a day, which it reads, and
	// nudge.json keeps this time.
	return until.UTC(), true
}

// nudgeSnoozedThere is until when the nudges are snoozed on needs_command's
// machine at now (zero: they are not, or cfg has no needs_command): as read
// says, or, while the command gives no list (why), as its last list said
// (last, nudgeRecord.SnoozedThere), till that snooze's own end.
func nudgeSnoozedThere(cfg config.Nudge, read nudgeNeeds, why error, last, now time.Time) time.Time {
	if len(cfg.NeedsCommand) == 0 {
		return time.Time{}
	}
	if _, failed := errors.AsType[*nudgeNeedsError](why); !failed {
		return read.snoozed
	}
	if last.After(now) {
		return last
	}
	return time.Time{}
}

// nudgeRunCause is the cause of a run that failed, one per way
// nudgeFailureText says it: its timeout, the shutdown, its exit status, a
// start that failed, any other failure.
func nudgeRunCause(res execx.Result, err error) string {
	_, exited := errors.AsType[*execx.ExitError](err)
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.Is(err, context.Canceled):
		return "stopped"
	case exited || res.Code > 0:
		return fmt.Sprintf("exit %d", res.Code)
	case res.Code < 0:
		return "start"
	}
	return "failed"
}

// nudgeNeedsWire is `magnum needs --json` as needs_command prints it, each
// field the list needs a pointer, so that one left out is told from its
// zero value, and the snooze as it stands (nudgeSnoozeThere), so that one
// that is no time does not cost the list. An item's goto is not read: the
// nudges never run it.
type nudgeNeedsWire struct {
	At         *time.Time      `json:"at"`
	Factory    *bool           `json:"factory"`
	Review     *bool           `json:"review"`
	HomeUnread *bool           `json:"home_unread"`
	Items      *[]needyou.Item `json:"items"`
	Count      *int            `json:"count"`
	Snoozed    json.RawMessage `json:"nudges_snoozed_until"`
}

// nudgeNeedsList reads b as one list `magnum needs --json` prints: one JSON
// value with every field of the list, a count that is its items', and
// items whose keys are magnum's (nudgeKeyOK) from a daemon it knows, with
// the snooze of its machine at now. Fields a newer build adds are left
// alone. The error never quotes b.
func nudgeNeedsList(b []byte, now time.Time) (nudgeNeeds, error) {
	shape := func(format string, a ...any) (nudgeNeeds, error) {
		return nudgeNeeds{}, &nudgeNeedsError{cause: "shape", words: fmt.Sprintf(format, a...)}
	}
	var w nudgeNeedsWire
	dec := json.NewDecoder(bytes.NewReader(b))
	if err := dec.Decode(&w); err != nil || dec.Decode(&struct{}{}) != io.EOF {
		return nudgeNeeds{}, &nudgeNeedsError{cause: "json", words: "its output is not JSON of one list, as `magnum needs --json` prints it"}
	}
	for _, f := range []struct {
		name string
		set  bool
	}{{"at", w.At != nil}, {"factory", w.Factory != nil}, {"review", w.Review != nil}, {"home_unread", w.HomeUnread != nil},
		{"items", w.Items != nil}, {"count", w.Count != nil}} {
		if !f.set {
			return shape("its output has no %q, as `magnum needs --json` prints it", f.name)
		}
	}
	if *w.Count != len(*w.Items) {
		return shape("its count is not the number of its items")
	}
	for _, it := range *w.Items {
		if !nudgeKeyOK(it.Key) || !allKeysOK(it.Keys) {
			return shape("an item's key is not one magnum makes")
		}
		if it.Daemon != "" && it.Daemon != needyou.DaemonFactory && it.Daemon != needyou.DaemonReview {
			return shape("an item's daemon is neither %s nor %s", needyou.DaemonFactory, needyou.DaemonReview)
		}
	}
	until, ok := nudgeSnoozeThere(w.Snoozed, now)
	return nudgeNeeds{List: needyou.List{At: *w.At, Factory: *w.Factory, Review: *w.Review, HomeUnread: *w.HomeUnread, Items: *w.Items},
		snoozed: until, oddSnooze: !ok}, nil
}

// nudgeKeyOK reports whether k can be a key magnum makes: one line of
// UTF-8 text with no control character, at most nudgeKeyMax bytes, that
// does not read as a flag (a key reaches `magnum goto`'s argv and
// terminal-notifier's -group).
func nudgeKeyOK(k string) bool {
	return k != "" && len(k) <= nudgeKeyMax && !strings.HasPrefix(k, "-") && utf8.ValidString(k) &&
		!strings.ContainsFunc(k, unicode.IsControl)
}

func allKeysOK(keys []string) bool {
	for _, k := range keys {
		if !nudgeKeyOK(k) {
			return false
		}
	}
	return true
}

// needs reads what waits on you for a pass (nudgeNeedsNow). A
// needs_command that gives no list is logged once per cause until it
// gives one again, which is logged once too; one the shutdown cut short is
// not logged.
func (n *nudgeLoop) needs(ctx context.Context, now time.Time) (nudgeNeeds, error) {
	list, err := nudgeNeedsNow(ctx, n.c, n.cfg, n.run, now)
	if len(n.cfg.NeedsCommand) == 0 || ctx.Err() != nil {
		return list, err
	}
	ne, failed := errors.AsType[*nudgeNeedsError](err)
	switch {
	case failed && !n.needsFailed[ne.cause]:
		if n.needsFailed == nil {
			n.needsFailed = map[string]bool{}
		}
		n.needsFailed[ne.cause] = true
		n.log.Warn("nudge: needs_command gave no list, so what waits on you is unknown: nothing new is said, and the waits "+
			"heard are kept for "+nudgeKeptFor, "err", ne.words)
	case !failed && len(n.needsFailed) > 0:
		clear(n.needsFailed)
		n.log.Info("nudge: needs_command gives the list again")
	}
	return list, err
}

// snoozed is until when the nudges are snoozed for a pass that read read
// (or no list: why): the later of this machine's own snooze and of the one
// on needs_command's machine (nudgeSnoozedThere), which the record keeps for
// the passes that get no list. A snooze there that does not count is logged
// once an hour.
func (n *nudgeLoop) snoozed(read nudgeNeeds, why error, now time.Time) time.Time {
	if read.oddSnooze {
		n.warn(now, "snooze", "nudge: the snooze that needs_command's list gives "+nudgeOddSnooze)
	}
	n.rec.SnoozedThere = nudgeSnoozedThere(n.cfg, read, why, n.rec.SnoozedThere, now)
	if own := readNudgeSnooze(n.c.Layout); own.After(n.rec.SnoozedThere) {
		return own
	}
	return n.rec.SnoozedThere
}

// nudgeOddSnooze is what the log and status say of a snooze that
// nudgeSnoozeThere does not count.
const nudgeOddSnooze = "is no time, or ends later than the longest snooze (7d) would: it does not count"

// nudgeClickBin is the binary a notification's click runs (`<bin> goto <key>`):
// none while cfg's needs_command reads the list from another machine,
// whose waits this machine's goto does not show.
func nudgeClickBin(cfg config.Nudge, bin string) string {
	if len(cfg.NeedsCommand) > 0 {
		return ""
	}
	return bin
}
