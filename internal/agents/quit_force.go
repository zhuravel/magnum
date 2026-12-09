package agents

// The look right before a hard quit's first key (QuitOrForce): the engine's
// quit before a checkout moves goes on the hard way only from an agent at
// rest, and this look holds that at the moment the keys go, under the
// session's turn, whatever the plain quit's look said a minute or a second
// before (the review of 25478e7e, P1 and P2: the hard quit's keys went with
// no look at status, dialog or composer, and a person's program started in
// the pane after the agent quit got the exit keys and its pane closed).

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/herdr"
	"github.com/zhuravel/magnum/internal/store"
)

// forceWhen is when forceLook looks, for its refusals' words.
const forceWhen = "right before its hard quit, no key sent"

// forced is what forceLook found: gone, the pane is gone or an idle shell
// (its agent quit); agent, the session's agent the snapshot listed in the
// pane, which the looks before the hard quit's next keys look for again;
// leader, off herdr, the process group the look saw lead the pane (0 on
// herdr), which the hard quit's keys then need; draft, the file the
// composer's text went to ("" none).
type forced struct {
	gone   bool
	agent  herdr.AgentInfo
	leader int
	draft  string
}

// forceLook is QuitOrForce's look at session s's pane right before the hard
// quit's first key. gone: the pane is gone or an idle shell (its agent
// quit). Otherwise it needs a fresh snapshot to list the session's agent,
// of the session's kind, in its pane, and off herdr a program of that kind
// leading its foreground (LookNoAgent otherwise: the agent quit and
// something else runs there, or it cannot be told), and then the pane at
// rest as the early quit's look reads it (restLook: the agent idle or
// done, a screen that can be read, no dialog, a bare composer or the text
// terms.Composer names). That text is saved to terms.DraftDir first
// (saveDraft), and draft names the file, or terms.Draft when it is a
// regular file of terms.DraftDir already (an earlier hard quit saved that
// text there; a path elsewhere gets a fresh copy); a text that cannot be
// saved is not cleared. No proof of the conversation is asked for: that is what the
// hard quit goes on without. leader is the group the look saw lead the
// pane (off herdr), the hard quit's target from then on.
func (m *Manager) forceLook(ctx context.Context, s store.Session, terms ForceTerms) (forced, error) {
	pane, kind := store.Deref(s.HerdrPaneID), m.sessionKind(s)
	refuse := func(what string) (forced, error) {
		return forced{}, &QuitLookError{SessionID: s.ID, Cause: LookNoAgent, What: what, When: forceWhen}
	}
	if pane == "" {
		return refuse("it records no pane to look at")
	}
	snap, err := m.d.Herdr.Snapshot(ctx)
	if err != nil {
		return forced{}, fmt.Errorf("agents: quit session %d: read the panes before its hard quit: %w", s.ID, err)
	}
	a, ok := findAgent(snap, s)
	if !ok || a.PaneID != pane {
		pi, err := m.d.Herdr.PaneProcessInfo(ctx, pane)
		if isGone(err) || err == nil && herdr.IdleShell(pi) {
			return forced{gone: true}, nil
		}
		return refuse(fmt.Sprintf("pane %s shows no agent of %s", pane, Role(s.Role).Label()))
	}
	if a.Agent != kind {
		return refuse(fmt.Sprintf("pane %s runs a %s agent, the session runs %s", pane, a.Agent, kind))
	}
	look, quit, err := m.restLook(ctx, s, pane, a, forceWhen, terms.Composer, kind)
	if err != nil || quit {
		return forced{gone: quit}, err
	}
	out := forced{agent: a, leader: m.lookLeader(pane, look)}
	switch fi, err := os.Lstat(terms.Draft); {
	case look.composer == nil:
		return out, nil
	case terms.Draft != "" && err == nil && fi.Mode().IsRegular() && filepath.Dir(terms.Draft) == filepath.Clean(terms.DraftDir): // the text that file holds: the composer passed only with terms.Composer's digest
		out.draft = terms.Draft
		return out, nil
	}
	if out.draft, err = m.saveDraft(s, terms.DraftDir, look.composer); err != nil {
		return forced{}, &QuitLookError{SessionID: s.ID, Cause: LookComposer, When: forceWhen,
			What: fmt.Sprintf("%s's composer holds text that could not be saved (%s), so it is not cleared", Role(s.Role).Label(), err.Error())}
	}
	return out, nil
}

// foregroundRuns reports whether a process of pi's foreground is of kind:
// its name or its argv0's base name is the kind's, as the bridge tells a
// kind's program (herdrshim's isKind; Claude Code's process is named by its
// version, its argv0 is claude).
func foregroundRuns(pi herdr.ProcessInfo, kind string) bool {
	return kind != "" && slices.ContainsFunc(pi.Foreground, func(p herdr.Process) bool {
		return p.Name == kind || len(p.Argv) > 0 && path.Base(p.Argv[0]) == kind || p.Argv0 != "" && path.Base(p.Argv0) == kind
	})
}

// saveDraft writes lines, what the screen showed of session s's composer,
// to <dir>/<role>-<time>.txt, 0600: the text a hard quit is about to clear,
// for the person whose draft it may be. The write is confined to dir's
// parent (os.Root, the PR's report folder): dir is made there, 0700, and
// must be a folder of its own, never a symlink (a symlinked dir gets
// nothing, the save failing), and a symlink at the file's name is replaced,
// never followed (fsx.WriteFileAtomicIn). The text is never logged nor sent
// anywhere; the file's path is what callers name.
func (m *Manager) saveDraft(s store.Session, dir string, lines []string) (string, error) {
	if dir == "" {
		return "", errors.New("no folder to save it to")
	}
	parent, sub := filepath.Split(filepath.Clean(dir))
	if err := os.MkdirAll(parent, 0o700); err != nil {
		return "", fmt.Errorf("the PR's report folder: %w", err)
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return "", fmt.Errorf("the PR's report folder: %w", err)
	}
	defer root.Close()
	if err := root.Mkdir(sub, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", fmt.Errorf("the drafts folder: %w", err)
	}
	switch fi, err := root.Lstat(sub); {
	case err != nil:
		return "", fmt.Errorf("the drafts folder: %w", err)
	case !fi.IsDir():
		return "", fmt.Errorf("the drafts folder %s is no folder of its own (%s)", dir, fi.Mode().Type())
	}
	drafts, err := root.OpenRoot(sub)
	if err != nil {
		return "", fmt.Errorf("the drafts folder: %w", err)
	}
	defer drafts.Close()
	name := fmt.Sprintf("%s-%s.txt", s.Role, m.now().UTC().Format("20060102T150405Z"))
	if err := fsx.WriteFileAtomicIn(drafts, name, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		return "", fmt.Errorf("the draft: %w", err)
	}
	return filepath.Join(dir, name), nil
}
