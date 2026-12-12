package pipeline

// The PR's Jira ticket (DECISIONS "A round hands the judge the PR's Jira
// ticket"): a first review checked the description's claims but never what
// the task asked for. With [jira] on, a round reads the issue the PR names
// once, before the stages of its first head, and writes it as ticket.md in
// each head's report directory; every judge prompt names the file
// (`ticket`), and the skill compares the description's scope and the PR's
// behaviour with it. The key is the first one a tracker on the [jira] site
// knows in the PR's title, else in its head branch (the description is not
// read: the round has no copy of it and reads none from GitHub). With
// [linear] on, a tracker on linear.app counts too, and its key is read from
// Linear (Runner.Linear, internal/linear), with [jira] off as well, as the
// same ticket.md (DECISIONS "Magnum reads Linear issues"). The issue
// is data, never in a prompt or an event: those carry the key, the status
// name, the number of requirement fields and sizes. A blind replay reads
// the ticket too (the requirements predate the PR), with only the comments
// written by its head's commit time, so no answer written after the head
// reaches its judge (DECISIONS "The ticket file carries the issue's
// comments").

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/jira"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// TicketFile is the PR's Jira issue (jira.Ticket.Markdown), in the round's
// report directory.
const TicketFile = "ticket.md"

// Tickets reads issues: *jira.Client for Jira's, *linear.Client for
// Linear's, each made once per daemon start.
type Tickets interface {
	Ticket(ctx context.Context, key string) (jira.Ticket, error)
	// WarnTokenFile reports whether a token file problem is a warning:
	// true once per daemon start, then false (info), as the config's
	// warning already names it.
	WarnTokenFile() bool
}

// ticketKey is the issue key pr names and whether it is a Linear issue's:
// the first key of one of the repository's trackers (Config.TrackersFor)
// whose template is on the [jira] site (Jira.Names) or, with [linear] on, on
// linear.app (Tracker.Linear), in its title, else in its head branch; ""
// when neither names one. A Linear tracker's key never counts while
// [linear] is off, and a Jira key is never Linear's.
func ticketKey(cfg *config.Config, repo string, pr store.PR) (key string, linear bool) {
	var trackers []config.Tracker
	for _, t := range cfg.TrackersFor(repo) {
		if cfg.Jira.Names(t.URL) || cfg.Linear.On() && t.Linear() {
			trackers = append(trackers, t)
		}
	}
	if len(trackers) == 0 {
		return "", false
	}
	for _, text := range []string{store.Deref(pr.Title), store.Deref(pr.HeadRef)} {
		if key, _ := config.Issue(text, trackers); key != "" {
			i := slices.IndexFunc(trackers, func(t config.Tracker) bool { return strings.HasPrefix(key, t.Prefix) })
			return key, i >= 0 && trackers[i].Linear() && !cfg.Jira.Names(trackers[i].URL)
		}
	}
	return "", false
}

// readTicket reads the issue the PR names (ticketKey) from its tracker, nil
// when there is none: [jira] and [linear] off, no key (an info line), or a
// failure, which warns with its class (jira.Error, which Linear's errors are
// too) and goes on; a token file problem warns once per daemon start
// (Tickets.WarnTokenFile, per tracker), then is info. A Linear key is read
// with [jira] off too, and never from Jira.
func (rd *round) readTicket(ctx context.Context) *jira.Ticket {
	cfg := rd.r.Config
	jiraOn, linearOn := rd.r.Tickets != nil && cfg.Jira.On(), rd.r.Linear != nil && cfg.Linear.On()
	if !jiraOn && !linearOn {
		return nil
	}
	key, isLinear := ticketKey(cfg, rd.owner+"/"+rd.name, rd.in.PR)
	if key == "" || isLinear && !linearOn || !isLinear && !jiraOn {
		rd.event(ctx, "info", "round.ticket", fmt.Sprintf("no %s in the title or the head branch: no %s", trackersWord(cfg, jiraOn, linearOn),
			TicketFile), nil)
		return nil
	}
	tickets, tracker := rd.r.Tickets, "Jira"
	if isLinear {
		tickets, tracker = rd.r.Linear, "Linear"
	}
	t, err := tickets.Ticket(ctx, key)
	if err == nil {
		return &t
	}
	if ctx.Err() != nil {
		return nil
	}
	level, data := "warn", map[string]any{"key": key}
	if je, ok := errors.AsType[*jira.Error](err); ok {
		data["class"] = je.Class
		if je.Code != 0 {
			data["code"] = je.Code
		}
		if je.Class == jira.ClassTokenFile && !tickets.WarnTokenFile() {
			level = "info"
		}
	}
	rd.event(ctx, level, "round.ticket", fmt.Sprintf("could not read the %s issue %s; the judge goes without it: %v", tracker, key, err), data)
	return nil
}

// trackersWord names the keys a round looks for, in its info line: "Jira
// issue key of a tracker on <site>" with [jira] on alone (its words before
// Linear), "Linear issue key of a tracker on linear.app" with [linear] on
// alone, both with both.
func trackersWord(cfg *config.Config, jiraOn, linearOn bool) string {
	switch {
	case jiraOn && linearOn:
		return "Jira or Linear issue key of a tracker on " + cfg.Jira.URL + " or linear.app"
	case linearOn:
		return "Linear issue key of a tracker on linear.app"
	}
	return "Jira issue key of a tracker on " + cfg.Jira.URL
}

// writeTicket writes ticket.md for the head under review, beside its
// docs.json (a restart writes the new head's), reading the issue once a
// round (readTicket), and keeps its path for the judge prompts in
// rd.ticketFile; "" when there is none, and an earlier round's file on this
// head is removed. A continued turn reads nothing: its prompt names the
// paused turn's file when there is one. A local round reads nothing either:
// its ticket is the factory's file (Local.TicketFile), when it is there. Each head's file is a round.ticket
// event naming the key, the status, the requirement fields and the sizes.
func (rd *round) writeTicket(ctx context.Context) {
	rd.ticketFile = ""
	if l := rd.in.Local; l != nil {
		// A local round's ticket is the factory's file, read from Jira
		// before the round: nothing is read here.
		if l.TicketFile != "" && fsx.Exists(l.TicketFile) {
			rd.ticketFile = l.TicketFile
		}
		return
	}
	path := filepath.Join(rd.dir, TicketFile)
	if rd.in.Kind == KindContinue {
		if fsx.Exists(path) {
			rd.ticketFile = path
		}
		return
	}
	if !rd.ticketRead {
		rd.ticketRead = true
		rd.ticket = rd.readTicket(ctx)
		if rd.ticket != nil && rd.in.Blind {
			rd.ticket = rd.asOfHead(ctx, *rd.ticket)
		}
	}
	t := rd.ticket
	if t == nil {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) && ctx.Err() == nil {
			rd.event(ctx, "warn", "round.ticket", fmt.Sprintf("could not remove an earlier round's %s: %v", TicketFile, err), nil)
		}
		return
	}
	md := t.Markdown()
	if err := fsx.WriteFileAtomic(path, md, 0o600); err != nil {
		if ctx.Err() == nil {
			rd.event(ctx, "warn", "round.ticket", fmt.Sprintf("could not write %s; the judge goes without it: %v", TicketFile, err), map[string]any{"key": t.Key})
		}
		return
	}
	rd.ticketFile = path
	status := textx.Clip(t.Status, 60)
	rd.event(ctx, "info", "round.ticket", fmt.Sprintf("%s: %s (%s), %s, %s, %d bytes", TicketFile, t.Key, status,
		textx.Count(len(t.Fields), "requirement field", "requirement fields"), textx.Count(len(t.Comments), "comment", "comments"), len(md)),
		map[string]any{"key": t.Key, "status": status, "fields": len(t.Fields), "comments": len(t.Comments), "description_bytes": t.DescriptionBytes,
			"bytes": len(md), "file": path})
}

// asOfHead is a blind replay's ticket: t with only the comments written by
// its head's commit time (Git.CommitTime in the checkout; Ticket.CommentsAsOf),
// so no answer written after the head reaches its judge. A replay whose
// head time cannot be read keeps no comment, with one info line.
func (rd *round) asOfHead(ctx context.Context, t jira.Ticket) *jira.Ticket {
	var at time.Time
	err := errors.New("no git")
	if rd.r.Git != nil {
		at, err = rd.r.Git.CommitTime(ctx, rd.in.SlotPath, rd.in.TargetSHA)
	}
	if err != nil {
		at = time.Time{}
		if ctx.Err() == nil {
			rd.event(ctx, "info", "round.ticket", fmt.Sprintf("a blind replay without its head's commit time: no comments in %s: %v", TicketFile, err),
				map[string]any{"key": t.Key})
		}
	}
	t = t.CommentsAsOf(at)
	return &t
}
