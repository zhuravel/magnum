package agents

// The Docker stacks of the scratch folders (DECISIONS "magnum ends the Docker
// stacks its agents started in a scratch folder before the folder goes"): on
// 2026-12-15 a compose stack a review agent had started in its scratch folder
// six days before (an app, postgres and redis) still ran, holding 7.5 GB in
// the Docker VM, long after magnum emptied and removed the folder. Now each
// removal of a folder (a round's end, a retire) first ends the stacks whose
// containers all started in it, and the sweep ends those of the folders it
// removes or that are gone. Only a stack inside a folder no agent at work
// owns is ended; Docker stopped or failing ends nothing and never holds the
// removal (internal/dockerx runs no command while its socket does not
// answer).

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/dockerx"
	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/store"
)

// The events of a Docker stack an agent left in a scratch folder: its end
// before the folder went (warn: an agent left it up), naming its project,
// containers, working directory and folder; and an end that failed (warn),
// the folder emptied or removed all the same.
const (
	EventScratchStackEnded  = "scratch.stack_ended"
	EventScratchStackFailed = "scratch.stack_failed"
)

// Stacks are the machine's Docker Compose stacks (*dockerx.Client): their
// list, and one's end with its volumes. Both return dockerx.ErrNotRunning,
// with no command run, while Docker does not answer.
type Stacks interface {
	Stacks(ctx context.Context) ([]dockerx.Stack, error)
	Down(ctx context.Context, s dockerx.Stack) error
}

// stackPass is one pass's read of the stacks (Deps.Stacks): made once, at
// the first folder that needs it, and the projects the pass ended.
type stackPass struct {
	read  bool
	list  []dockerx.Stack
	ended map[string]bool
}

// stacks is the pass's list, read once: none without Deps.Stacks, while
// Docker does not answer (a debug line) or when the list fails (a
// warning).
func (m *Manager) stacks(ctx context.Context, p *stackPass) []dockerx.Stack {
	if p.read || m.d.Stacks == nil {
		return p.list
	}
	p.read, p.ended = true, map[string]bool{}
	list, err := m.d.Stacks.Stacks(ctx)
	switch {
	case errors.Is(err, dockerx.ErrNotRunning):
		m.logAt(slog.LevelDebug, "agents: no Docker stack ends with the scratch folders: %v", err)
	case err != nil:
		m.logErr(ctx, err, "agents: the Docker stacks were not read, so none ends with the scratch folders: %v", err)
	default:
		p.list = list
	}
	return p.list
}

// endStacks ends, before folder dir is emptied or removed, every stack of
// the pass whose containers all started in it (dockerx.Stack.Within), each
// with its event on subject (endStack). The caller has checked that no
// agent at work owns dir.
func (m *Manager) endStacks(ctx context.Context, p *stackPass, subject, role, dir string) {
	for _, st := range m.stacks(ctx, p) {
		if p.ended[st.Project] || !st.Within(dir) {
			continue
		}
		p.ended[st.Project] = true
		m.endStack(ctx, subject, role, dir, st)
	}
}

// endStack ends stack st, started in folder: `docker compose down
// --volumes` (Deps.Stacks.Down) and EventScratchStackEnded, or
// EventScratchStackFailed when it failed (the removal goes on all the same).
func (m *Manager) endStack(ctx context.Context, subject, role, folder string, st dockerx.Stack) {
	names := st.Names()
	data := map[string]any{"project": st.Project, "containers": names, "dir": st.Dir, "folder": folder}
	if role != "" {
		data["role"] = role
	}
	what := fmt.Sprintf("the Docker stack %s that an agent started in %s (%s)", st.Project, st.Dir, strings.Join(names, ", "))
	if err := m.d.Stacks.Down(ctx, st); err != nil {
		data["error"] = err.Error()
		m.event(ctx, subject, "warn", EventScratchStackFailed, fmt.Sprintf("%s did not end before its scratch folder went: %v", what, err), data)
		return
	}
	m.event(ctx, subject, "warn", EventScratchStackEnded, fmt.Sprintf("ended %s, with its volumes, before its scratch folder went", what), data)
}

// endOrphanStacks ends, before the sweep, the stacks in roots (the space's)
// whose folder (<root>/<entry>) no starting, live or lost session owns
// (owners), this process does not hold, and that is gone or at least
// scratch.MinAge old: a folder the sweep removes, or one that went while
// Docker was stopped or under a build before this one. Each is ended on the
// subject of the PR whose session last named the folder, else the daemon's
// (""). Once ctx ended it ends no stack more.
func (m *Manager) endOrphanStacks(ctx context.Context, roots []string, owners map[string][]store.Session) {
	var p stackPass
	var named map[string]store.Session
	for _, st := range m.stacks(ctx, &p) {
		if ctx.Err() != nil {
			return
		}
		folder, ok := stackFolder(st, roots)
		if !ok || len(owners[folder]) > 0 || m.d.Scratch.Held(folder) || !m.folderSwept(folder) {
			continue
		}
		if named == nil {
			named = m.lastNamed(ctx)
		}
		subject, role := "", ""
		if s, ok := named[folder]; ok {
			subject, role = m.prSubject(ctx, s.PRID), s.Role
		}
		m.endStack(ctx, subject, role, folder, st)
	}
}

// stackFolder is the entry of one of roots that stack st started in
// (<root>/<first element of its directory under the root>), when every
// container of st is in it.
func stackFolder(st dockerx.Stack, roots []string) (string, bool) {
	for _, root := range roots {
		rel, err := filepath.Rel(root, st.Dir)
		if err != nil || rel == "." || !filepath.IsLocal(rel) {
			continue
		}
		first, _, _ := strings.Cut(rel, string(filepath.Separator))
		if folder := filepath.Join(root, first); st.Within(folder) {
			return folder, true
		}
	}
	return "", false
}

// folderSwept reports whether folder is gone or as old as the sweep removes
// (scratch.MinAge): one younger, or that cannot be read, keeps its stack.
func (m *Manager) folderSwept(folder string) bool {
	fi, err := os.Lstat(folder)
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	return err == nil && m.now().Sub(fi.ModTime()) >= scratch.MinAge
}

// lastNamed maps each folder a retired session names to the newest such
// session (a read that fails maps none).
func (m *Manager) lastNamed(ctx context.Context) map[string]store.Session {
	out := map[string]store.Session{}
	sessions, err := m.d.Store.SessionsInStates(ctx, scratchRetired...)
	if err != nil {
		m.logErr(ctx, err, "agents: the retired sessions were not read; the stacks the sweep ends name no PR: %v", err)
		return out
	}
	slices.SortFunc(sessions, func(a, b store.Session) int { return cmp.Compare(a.ID, b.ID) })
	for _, s := range sessions {
		if d := m.scratchDir(s); d != "" {
			out[d] = s
		}
	}
	return out
}
