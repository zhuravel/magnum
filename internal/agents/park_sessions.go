package agents

// The idle park's early park (DECISIONS "An idle agent parks once keeping
// it live stops paying"): the engine parks the agents of a PR that idled
// past their threshold while another agent of the PR stays live, one
// session at a time, with Park's guards, and ends it as the PR's park ends:
// once its quit reached an idle shell, the session's own pane is closed
// (herdr drops an agent with its pane) and then the session is parked, as
// the PR's park closes the workspace before it retires the sessions. No
// start can come in between: it needs the PR's reservation.

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// The events of one session's early park (ParkSessions), info each, with
// the role, the session, its pane and agent: its begin, its end as parked
// (ok) and its failure (fail, with the cause). The engine's pr.parked sums
// the park up, and its pr.park_failed warns once per cause.
const (
	EventSessionParkBegin  = "pr.session_park_begin"
	EventSessionParked     = "pr.session_parked"
	EventSessionParkFailed = "pr.session_park_failed"
)

// ParkSessions parks the live sessions of pr that ids names, and only
// them: the idle park's early park of the agents past their threshold while
// another agent of the PR stays live (the engine's parkEarly, which runs it
// under the PR's reservation). It keeps Park's
// guards over a fresh snapshot (ErrBusy while a run of the PR is pending,
// submitted or working, or a selected agent works or is blocked; the
// session ids herdr shows recorded first) and refuses, before it quits any,
// a selected session with no conversation to resume (resumable): only a
// conversation the next round resumes is worth an early park. A selected
// session whose agent herdr no longer lists is parked without a key when
// its pane is an idle shell (ErrBusy, before any key, when the pane runs
// something). Each selected agent herdr lists is quit by earlyQuit (one
// ctrl+c and its kind's exit keys, a kind without them two ctrl+c, then the
// wait for an idle shell; never the hard mode: one that does not quit stays
// live with ErrBusy and waits for the PR's park). Once
// its pane is an idle shell, that pane is closed and then the session is
// parked (parkOne); a pane the close refuses or herdr fails to close is
// left for a later CloseRetiredPanes, the session parked all the same. The
// workspace stays while other panes live. Ids of sessions no longer live
// are skipped. Each session's park
// records its begin, ok and fail (EventSessionParkBegin ...), and a failure
// does not stop the other sessions: parked are the sessions it parked, and
// the failures come back joined beside them.
func (m *Manager) ParkSessions(ctx context.Context, pr store.PR, ids []int64) (parked []store.Session, err error) {
	sessions, err := m.d.Store.SessionsByPR(ctx, pr.ID)
	if err != nil {
		return nil, fmt.Errorf("agents: park sessions of pr %d: %w", pr.Number, err)
	}
	selected := slices.DeleteFunc(sessions, func(s store.Session) bool { return !isLive(s) || !slices.Contains(ids, s.ID) })
	if len(selected) == 0 {
		return nil, nil
	}
	if err := m.parkCheckRuns(ctx, pr); err != nil {
		return nil, err
	}
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return nil, fmt.Errorf("agents: park sessions of pr %d: %w", pr.Number, err)
	}
	if on := unlistedOf(snap, selected); len(on) > 0 {
		return nil, fmt.Errorf("agents: park sessions of pr %d: %w", pr.Number, errUnlisted(on))
	}
	if err := m.parkCheckLive(ctx, pr, snap, selected); err != nil {
		return nil, err
	}
	panes := paneIndex(snap)
	for _, s := range selected {
		if !m.resumable(s) {
			return nil, fmt.Errorf("agents: park sessions of pr %d: %s session %d has no conversation to resume", pr.Number, Role(s.Role).Label(), s.ID)
		}
		if _, listed := findAgent(snap, s); listed {
			continue
		}
		if p, ok := panes[store.Deref(s.HerdrPaneID)]; ok {
			// No agent herdr lists for it: its pane must be an idle shell, not
			// a command or an agent herdr does not count as the session's.
			if err := m.parkCheckPane(ctx, pr, snap, p); err != nil {
				return nil, fmt.Errorf("%w (%s pane)", err, Role(s.Role).Label())
			}
		}
	}
	subject := m.prSubject(ctx, pr.ID)
	var errs []error
	for _, s := range selected {
		if err := m.parkSession(ctx, subject, snap, s); err != nil {
			errs = append(errs, err)
			if ctx.Err() != nil {
				break
			}
			continue
		}
		parked = append(parked, s)
	}
	if len(errs) > 0 {
		return parked, fmt.Errorf("agents: park sessions of pr %d: %w", pr.Number, errors.Join(errs...))
	}
	return parked, nil
}

// parkSession parks session s alone (ParkSessions) between its begin and
// its ok or fail event: the agent snap lists for it is quit until its pane
// is an idle shell, then s is parked.
func (m *Manager) parkSession(ctx context.Context, subject string, snap herdr.Snapshot, s store.Session) error {
	label := Role(s.Role).Label()
	a, listed := findAgent(snap, s)
	agent := store.Deref(s.AgentName)
	if a.Name != "" {
		agent = a.Name
	}
	data := map[string]any{"role": s.Role, "session": s.ID, "pane": store.Deref(s.HerdrPaneID), "agent": agent}
	m.event(ctx, subject, "info", EventSessionParkBegin, fmt.Sprintf("parking %s (session %d) alone", label, s.ID), data)
	note, err := m.parkOne(ctx, snap, s, a, listed)
	if err != nil {
		m.event(ctx, subject, "info", EventSessionParkFailed, fmt.Sprintf("%s (session %d) was not parked: %v", label, s.ID, err), data)
		return err
	}
	m.event(ctx, subject, "info", EventSessionParked, fmt.Sprintf("parked %s (session %d)%s; the next round resumes its conversation", label, s.ID, note), data)
	return nil
}

// parkEndTimeout bounds the end of one session's early park, its pane's
// close and its retire, which run even when the park's context ended.
const parkEndTimeout = 10 * time.Second

// parkOne quits the agent of session s when herdr listed it (listed, as
// a), until its pane is an idle shell (earlyQuit), then closes s's own pane
// and parks s, in that order, as the PR's park closes its workspace before
// it retires the sessions: a parked row whose pane herdr still showed with
// the quit conversation would be restored as live by the next start's
// Recover. The close and the retire run on a context a stop cannot cut
// (parkEndTimeout), so a stop never lands between them; a crash after the
// close leaves a live row without a pane, which the observer turns into an
// ordinary lost session, still resumable. A close the check refuses
// (something runs there, or herdr shows the pane as no longer the
// session's) or herdr fails parks s all the same, its pane left for a later
// CloseRetiredPanes, as after the PR's park; note says so for
// the ok event, and how the agent quit when its exit keys quit it.
func (m *Manager) parkOne(ctx context.Context, snap herdr.Snapshot, s store.Session, a herdr.AgentInfo, listed bool) (note string, err error) {
	release, err := m.turnAt(ctx, s.ID) // no note to s until it is parked (Tell)
	if err != nil {
		return "", fmt.Errorf("agents: quit session %d: %w", s.ID, err)
	}
	defer release()
	if listed {
		exitKeys, waited, err := m.earlyQuit(ctx, &s, a)
		switch {
		case err != nil:
			return "", err
		case waited != nil:
			return "", quitBusy(s, waited) // it did not quit: live, as after Quit
		case exitKeys:
			note = "; quit with its exit keys"
		}
	}
	ectx, cancel := context.WithTimeout(context.WithoutCancel(ctx), parkEndTimeout)
	defer cancel()
	switch closed, err := m.closeOwnPane(ectx, snap, s); {
	case err != nil:
		m.logErr(ctx, err, "agents: early park of session %d: its pane stays for a later close: %v", s.ID, err)
		note += fmt.Sprintf("; its pane %s stays for a later close (%v)", store.Deref(s.HerdrPaneID), err)
	case closed:
		note += fmt.Sprintf("; its pane %s closed", store.Deref(s.HerdrPaneID))
	}
	return note, m.retireAs(ectx, s, store.SessionParked)
}

// earlyQuit is the early park's quit of session s's agent, which the
// park's snapshot listed as a: one ctrl+c (the session id recorded first,
// s.SessionID too), then, after 1 s, the kind's exit keys (Kind.ExitKeys,
// Claude's /exit) and a wait of up to QuitIdleTimeout for the pane to be an
// idle shell (sendExitKeys, the hard quit's): two ctrl+c did not quit
// Claude 2.1.301 nor 2.1.303 at its idle prompt, one ctrl+c and its /exit
// did. The same look (idlePrompt) runs before the ctrl+c and again before
// the exit keys: the conversation the park found, taken before the ctrl+c
// (the snapshot's agent_session, else the id s recorded: the ctrl+c's id
// refresh records whatever herdr shows then; off herdr, where the snapshot
// names none, the row's, which the agent's own hooks must have named from
// the pane: conversation_proof.go), idle at a bare composer with
// no dialog on screen. Off herdr each key also goes only while the process
// the look proved still leads the pane's foreground right before it
// (leaderKeys: herdr-core's adapter looks on this machine). A screen that
// is not bare before the ctrl+c gets no key at all; one that changes
// during the pause gets the ctrl+c alone; an
// agent gone before the ctrl+c gets none, and one the ctrl+c quit no exit
// keys. Nothing is forced: a pane still no idle shell after them comes back
// as waited, as interrupt's. A kind without exit keys, or a session that
// records no pane, is quit with two ctrl+c (interrupt). exitKeys: the exit
// keys quit it. Quit quits a listed agent of a kind with exit keys here too.
func (m *Manager) earlyQuit(ctx context.Context, s *store.Session, a herdr.AgentInfo) (exitKeys bool, waited, err error) {
	k, ok := m.kindSpec(m.sessionKind(*s))
	pane := store.Deref(s.HerdrPaneID)
	if !ok || len(k.ExitKeys) == 0 || pane == "" {
		waited, err := m.interrupt(ctx, s, &keyPlan{})
		return false, waited, err
	}
	conv := store.Deref(s.SessionID)
	if a.AgentSession != nil && a.AgentSession.Value != "" {
		conv = a.AgentSession.Value
	}
	leader, gone, err := m.idlePrompt(ctx, *s, pane, a, conv, "before its ctrl+c, no key sent")
	if err != nil || gone {
		return false, nil, err
	}
	if gone, err := m.ctrlC(ctx, s, 1, &keyPlan{leader: leader}); err != nil || gone {
		return false, nil, err
	}
	if err := m.sleep(ctx, time.Second); err != nil {
		return false, nil, fmt.Errorf("agents: quit session %d: %w", s.ID, err)
	}
	leader, quit, err := m.idlePrompt(ctx, *s, pane, a, conv, "after its ctrl+c, no exit keys sent")
	if err != nil || quit {
		return false, nil, err
	}
	sent, waited, err := m.sendExitKeys(ctx, *s, pane, k.ExitKeys, leader)
	switch {
	case err != nil && !sent:
		return false, nil, fmt.Errorf("agents: quit session %d: exit keys: %w", s.ID, err)
	case err != nil:
		return false, nil, fmt.Errorf("agents: quit session %d: wait for an idle shell after its exit keys: %w", s.ID, err)
	}
	return waited == nil, waited, nil
}

// idlePrompt is earlyQuit's look at pane before each of its keys: quit
// when the pane is an idle shell or gone (the agent has quit, so no key is
// sent). Otherwise it fails with a *QuitLookError (ErrBusy), sending nothing
// (when says when, for the error), unless the pane shows a's agent at rest
// with no dialog and a bare composer (restLook, which reads what the pane
// shows first) and then herdr still has the conversation the park found in
// the pane (a's kind, conv as its agent_session value, and a's terminal when
// herdr gave one; off herdr, the record of the agent's own hooks and the
// process that ran them: conversationGap). So a refusal for want of that
// proof (LookUnproven) always comes from an agent at rest, with no dialog
// and a bare composer, the one refusal a caller may go on from the hard way
// (the engine's quit before a checkout moves). The screen is the last thing
// read from the backend, right before the key. herdr's send-keys delivers
// unconditionally, so a change between this look and the key stays
// possible (DECISIONS "An early park quits an agent with its kind's exit
// keys"). leader is, off herdr, the process the look proved (the pane's
// foreground leader, the record's group), which the key then needs to
// still lead the pane (leaderKeys); 0 on herdr.
func (m *Manager) idlePrompt(ctx context.Context, s store.Session, pane string, a herdr.AgentInfo, conv, when string) (leader int, quit bool, err error) {
	look, quit, err := m.restLook(ctx, s, pane, a, when, "", "")
	if err != nil || quit {
		return 0, quit, err
	}
	if gap := m.conversationGap(ctx, s, pane, a, look.pane, look.proc, conv); gap != "" {
		return 0, false, &QuitLookError{SessionID: s.ID, Cause: LookUnproven, What: fmt.Sprintf("pane %s %s", pane, gap), When: when}
	}
	if m.hintAt(pane) != "" {
		leader = look.proc.ForegroundPGID // the process the record proved (conversationGap)
	}
	return leader, false, nil
}

// paneAtRest is what restLook read of a pane at rest: its process and its
// pane, and the lines of a composer that held the text the caller allowed
// (nil when it was bare).
type paneAtRest struct {
	proc     herdr.ProcessInfo
	pane     herdr.Pane
	composer []string
}

// restLook is the look at session s's pane before a quit's key, from what
// the pane shows alone: quit when it is an idle shell or gone; otherwise a
// *QuitLookError (when says when) unless it runs a's agent (LookNoAgent),
// at rest (idle or done: LookNotIdle), with a screen that can be read
// (LookUnreadable), shows no dialog (LookDialog) and a bare composer, or
// one whose text has the digest allow names (LookComposer otherwise, with
// the digest it saw; allow "" allows none). With a kind, off herdr, a
// program of that kind must also lead the pane's foreground (LookNoAgent
// otherwise: the bridge names the registry's agent in its pane whatever
// runs there, a person's editor too).
func (m *Manager) restLook(ctx context.Context, s store.Session, pane string, a herdr.AgentInfo, when, allow, kind string) (paneAtRest, bool, error) {
	var look paneAtRest
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	switch {
	case isGone(err):
		return look, true, nil
	case err != nil:
		return look, false, fmt.Errorf("agents: quit session %d: the look at its pane %s: %w", s.ID, when, err)
	case herdr.IdleShell(pi):
		return look, true, nil
	}
	p, err := m.d.Herdr.PaneGet(ctx, pane)
	switch {
	case isGone(err):
		return look, true, nil
	case err != nil:
		return look, false, fmt.Errorf("agents: quit session %d: the look at its pane %s: %w", s.ID, when, err)
	}
	look.proc, look.pane = pi, p
	label := Role(s.Role).Label()
	refuse := func(cause QuitLook, what string) (paneAtRest, bool, error) {
		return look, false, &QuitLookError{SessionID: s.ID, Cause: cause, What: what, When: when}
	}
	if a.Agent == "" || p.Agent != a.Agent {
		return refuse(LookNoAgent, fmt.Sprintf("pane %s runs no %s agent", pane, a.Agent))
	}
	if kind != "" && m.hintAt(pane) != "" && !foregroundRuns(pi, kind) {
		return refuse(LookNoAgent, fmt.Sprintf("pane %s runs no %s program in its foreground", pane, kind))
	}
	if !idleStatus(p.AgentStatus) {
		return refuse(LookNotIdle, fmt.Sprintf("%s is %s", label, cmp.Or(string(p.AgentStatus), "of unknown status")))
	}
	text, err := m.readVisible(ctx, paneRef{pane: pane})
	switch {
	case err != nil: // its text alone: a read's timeout is no agent that did not quit (the PR's park stays plain)
		return refuse(LookUnreadable, fmt.Sprintf("%s's screen is unreadable (%s)", label, err.Error()))
	case dialogShown(text):
		return refuse(LookDialog, label+" shows a dialog")
	case bareComposer(text):
		return look, false, nil
	}
	region, ok := composerRegion(text)
	if digest := composerDigest(text); !ok || allow == "" || digest != allow {
		return look, false, &QuitLookError{SessionID: s.ID, Cause: LookComposer, What: label + "'s composer is not bare (" + composerShape(text) + ")", When: when, Digest: digest}
	}
	look.composer = region
	return look, false, nil
}

// The early park's composer (bareComposer): composerRuleLine is a rule of
// Claude Code's composer, a run of rule characters from column 0 (3 or
// more when unlabelled), maybe labelled with the session's name and closed
// by another run ("──── PR #12 claude-review - example ─", the top rule,
// its first run as long as the width leaves: 1 or 2 rule characters where
// the pane is 4 or 5 columns wider than the label), or, in a pane too
// narrow for a run before the label, the label alone from column 1 after a
// space, closed by a run (a 37-column pane's " PR #12 claude-simplify -
// examp… ─", the label cut with an ellipsis; its first character neither a
// space nor a rule character, so an indented rule is none), plainRuleLine
// one without a label (the bottom rule), each at least composerRuleMin
// runes long, the label included (a 53-column pane's top rule starts with
// 16 rule characters, a 37-column pane's with its label), so a short typed
// rule is content; barePrompt is its prompt line with nothing typed, a
// prompt mark alone (composerLine's marks), maybe between spaces, or before
// Claude Code's hint after an API error (claudeErrorHint), and promptStart a line that starts with one; composerStatusMax bounds the
// status lines under the bottom rule.
var (
	composerRuleLine = regexp.MustCompile(`^(?:[─━═]{3,}|[─━═]+ .* [─━═]+| [^\s─━═].* [─━═]+)$`)
	plainRuleLine    = regexp.MustCompile(`^[─━═]+$`)
	barePrompt       = regexp.MustCompile(`^[ \t]*[>❯›](?: +` + claudeErrorHint + `)?$`)
	promptStart      = regexp.MustCompile(`^\s*[>❯›]`)
)

const (
	composerRuleMin   = 20
	composerStatusMax = 6
)

// isComposerRule reports whether l, a screen's line without its trailing
// whitespace (outputLine also asks it of the line without its leading
// whitespace), is a rule of Claude Code's composer: composerRuleLine, at
// least composerRuleMin runes long. Every reader of the composer's rules
// asks it, so they all keep the one floor.
func isComposerRule(l string) bool {
	return utf8.RuneCountInString(l) >= composerRuleMin && composerRuleLine.MatchString(l)
}

// isBottomRule reports whether l, a screen's line without its trailing
// whitespace, is the bottom rule of Claude Code's composer: a composer rule
// (isComposerRule) without a label (plainRuleLine).
func isBottomRule(l string) bool { return isComposerRule(l) && plainRuleLine.MatchString(l) }

// bareComposer is the early park's strict test of an empty composer before
// its keys, stricter than composerEmpty and read from the screen's
// structure alone, its lines (screenText) split at LF with only their
// trailing whitespace trimmed (a CRLF's CR goes with it, any other CR
// stays): the bottom rule is the last unlabelled composer rule
// (isBottomRule), under which at most composerStatusMax non-blank status
// lines are skipped, none of them starting with a prompt mark; the top rule
// is the composer rule (isComposerRule) next above it; and the region
// between them must hold exactly one line, a prompt mark alone
// (barePrompt), as a session magnum prompted shows after its turn, or that
// mark before claudeErrorHint, whole and alone, as after a turn an API error
// ended. Any other placeholder (which a screen read cannot tell from typed text), a draft, a
// pasted block, a continuation line of any kind, a typed box or rule
// character, an empty region or no two rules is not bare.
func bareComposer(text string) bool {
	region, ok := composerRegion(text)
	return ok && len(region) == 1 && barePrompt.MatchString(region[0])
}

// composerRegion is the lines of the composer the screen's visible text
// shows, between its top and bottom rules as bareComposer finds them; false
// when it shows no two such rules (or a prompt mark under the bottom one).
func composerRegion(text string) ([]string, bool) {
	region, why := composerRegionWhy(text)
	return region, why == ""
}

// composerRegionWhy is composerRegion, with the reason there is none ("" when
// there is): no closing rule (a bottom rule within the last composerStatusMax
// status lines), a prompt line met first, going up from the bottom, or no top
// rule above the closing one. The reasons name a shape, never the screen's
// text (composerShape).
func composerRegionWhy(text string) (region []string, why string) {
	lines := strings.Split(screenText(text), "\n")
	for i, l := range lines {
		lines[i] = strings.TrimRightFunc(l, unicode.IsSpace)
	}
	bottom, status := -1, 0
	for i := len(lines) - 1; i >= 0 && bottom < 0; i-- {
		switch l := lines[i]; {
		case isBottomRule(l):
			bottom = i
		case l == "":
		case promptStart.MatchString(l):
			return nil, "a prompt line under no closing rule"
		default:
			if status++; status > composerStatusMax {
				return nil, fmt.Sprintf("no closing rule within the last %d lines", composerStatusMax)
			}
		}
	}
	if bottom < 0 {
		return nil, "no closing rule"
	}
	top := -1
	for i := bottom - 1; i >= 0 && top < 0; i-- {
		if isComposerRule(lines[i]) {
			top = i
		}
	}
	if bottom == 0 || top < 0 {
		return nil, "no top rule"
	}
	return lines[top+1 : bottom], ""
}

// composerShape says what restLook found in a composer that is not bare,
// for the refusal's words and so the park's event: how the screen's layout
// failed (composerRegionWhy), or how many lines the composer holds and how
// long the first is, in characters. Never the text: a person may have typed
// it, and the look cannot tell it from a suggestion Claude Code shows there
// as dim text, so the shape is what tells a misread screen from text left
// in the composer.
func composerShape(text string) string {
	region, why := composerRegionWhy(text)
	switch {
	case why != "":
		return "no composer on screen: " + why
	case len(region) == 0:
		return "its composer holds no line"
	case len(region) == 1:
		return fmt.Sprintf("its composer holds 1 line of %d characters", utf8.RuneCountInString(region[0]))
	}
	return fmt.Sprintf("its composer holds %d lines, the first %d characters long", len(region), utf8.RuneCountInString(region[0]))
}

// composerDigest is the SHA-256, in hex, of the composer's lines the
// screen's visible text shows (composerRegion), never the text itself: the
// same text shows the same digest from one look to the next, so a caller
// can tell text left there from text someone is typing. "" when the screen
// shows no composer to read.
func composerDigest(text string) string {
	region, ok := composerRegion(text)
	if !ok {
		return ""
	}
	sum := sha256.Sum256([]byte(strings.Join(region, "\n")))
	return hex.EncodeToString(sum[:])
}

// QuitLook is what a quit's look before its keys (earlyQuit's idlePrompt)
// found that kept them back (QuitLookError.Cause).
type QuitLook string

// The look's refusals.
const (
	LookNoAgent    QuitLook = "no agent"   // the pane runs no agent of the session's kind
	LookUnproven   QuitLook = "unproven"   // nothing proves the pane still runs the session's conversation
	LookNotIdle    QuitLook = "not idle"   // the agent's status is not idle or done (at work, blocked, unknown)
	LookUnreadable QuitLook = "unreadable" // its screen could not be read
	LookDialog     QuitLook = "dialog"     // its screen shows a dialog
	LookComposer   QuitLook = "composer"   // its composer is not bare
)

// QuitLookError is the refusal of a quit's look before its keys (earlyQuit's
// idlePrompt): nothing was typed, and it is ErrBusy. Cause says what the
// look found, What says it in words, When says when the look was ("before
// its ctrl+c, no key sent"). For a composer that is not bare (a draft, a
// paste, a prompt an interrupt put back, a placeholder), Digest is
// composerDigest of the screen the look read ("" when it shows no composer
// to read): the same text left there shows the same digest from one quit to
// the next, which is how a caller tells it from text someone is typing (the
// engine's quit before a checkout moves, reload_quit.go).
type QuitLookError struct {
	SessionID int64
	Cause     QuitLook
	What      string
	When      string
	Digest    string
}

func (e *QuitLookError) Error() string {
	return fmt.Sprintf("agents: quit session %d: %s %s: %v", e.SessionID, e.What, e.When, ErrBusy)
}

// Unwrap is ErrBusy: nothing was typed.
func (e *QuitLookError) Unwrap() error { return ErrBusy }

// dialogShown reports whether a pane's visible text shows a dialog magnum
// knows (a trust dialog, a permission prompt, the hooks review, the model
// switch's confirmation, the question at the resume of a long session), where an Enter would answer it.
func dialogShown(text string) bool {
	_, trust := detectTrustDialog(text)
	_, prompt := detectPermissionPrompt(text)
	_, hooks := detectHooksDialog(text)
	_, sw := detectSwitchDialog(text)
	_, resume := detectResumeDialog(text)
	return trust || prompt || hooks || sw || resume
}

// closeOwnPane closes session s's own pane, never another, once a fresh
// look finds only the shell in its foreground (CloseRetiredPanes' check),
// and a workspace the close leaves without a pane (closeEmptied over snap,
// the park's snapshot). The pane is the one the row records, so snap must
// show it is still the session's (herdrView.paneReason: an agent under the
// row's agent name, or no agent and the session's checkout): after herdr's
// restart its id may name another agent's pane or the operator's shell.
// closed is false when s records no pane or herdr no longer has it; err
// says why a pane was left (it is not the session's, something runs there,
// or herdr failed).
func (m *Manager) closeOwnPane(ctx context.Context, snap herdr.Snapshot, s store.Session) (closed bool, err error) {
	pane := store.Deref(s.HerdrPaneID)
	if pane == "" {
		return false, nil
	}
	if p, ok := paneIndex(snap)[pane]; ok {
		if why := m.viewOf(ctx, s.PRID, snap, []store.Session{s}).paneReason(p, s); why != "" {
			return false, fmt.Errorf("pane %s is not the session's: %s", pane, notTheirs(why))
		}
	}
	pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
	switch {
	case isGone(err):
		return false, nil
	case err != nil:
		return false, err
	case !herdr.IdleShell(pi):
		return false, fmt.Errorf("pane %s runs a command", pane)
	}
	if err := m.d.Herdr.PaneClose(ctx, pane); err != nil {
		if isGone(err) {
			return false, nil
		}
		return false, err
	}
	m.closeEmptied(ctx, snap, []string{pane})
	return true, nil
}
