package runaway

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/scratch"
)

// The two variables Env reads. Nothing else of an environment is kept.
const (
	envFolder = scratch.EnvDir
	envPR     = "MAGNUM_PR_URL"
)

// Env is what a process's environment says of its owner: the scratch folder
// that marks a process of magnum's agents ("" without one), and the pull
// request its pane works on as owner/repo#N ("" when none is named).
type Env struct {
	Folder string
	PR     string
}

var (
	// ErrHidden is the environment of a process the kernel shows none of:
	// macOS hides it for its own programs (/bin/sh, /bin/zsh, /bin/sleep) and
	// some others.
	ErrHidden = errors.New("the kernel shows no environment for it")
	// errEmpty is an environment that is empty where the kernel hides none
	// (Linux): it proves nothing and is not ErrHidden.
	errEmpty = errors.New("it is empty")
	// errUnproven is the refusal of a group for members that are not proven.
	errUnproven = errors.New("not proven")
	// errNotOurs is a group of which no member shows the marker: another
	// program's, as far as the guard can tell.
	errNotOurs = errors.New("no marker: not magnum's")
	// errGone is a group without a live member left.
	errGone = errors.New("the group is gone")
)

// ident names one process: its pid and start.
type ident struct {
	pid   int
	start int64
}

func (p Proc) ident() ident { return ident{p.PID, p.Start} }

// prURL is a pull request's URL, the only shape of MAGNUM_PR_URL Env takes,
// each part bounded: code of a pull request can set the variable, and what it
// matches reaches the log and the record file.
var prURL = regexp.MustCompile(`^https://[A-Za-z0-9.-]{1,253}/([A-Za-z0-9-]{1,39})/([A-Za-z0-9._-]{1,100})/pull/([0-9]{1,9})$`)

// noFolder stands for a marker whose value is no scratch folder: the value
// itself, of any length and content, is never kept.
const noFolder = "-"

// add takes one KEY=VALUE string into e when it is one of the two variables;
// conflict reports a second, different value of the marker.
func (e *Env) add(k, v string) (conflict bool) {
	switch k {
	case envFolder:
		if !isFolder(v) {
			v = noFolder
		}
		if e.Folder != "" && e.Folder != v {
			return true
		}
		e.Folder = v
	case envPR:
		if m := prURL.FindStringSubmatch(v); m != nil {
			e.PR = m[1] + "/" + m[2] + "#" + m[3]
		}
	}
	return false
}

// The daemons' scratch spaces, for their check of a folder's shape alone
// (Split reads the string and no disk).
var spaces = []*scratch.Space{scratch.New(scratch.Review, ""), scratch.New(scratch.Factory, "")}

// isFolder reports whether dir has the shape of a pane's scratch folder:
// <top>/.ms/<r or f>/<8 characters of base32>, clean, absolute, at most
// scratch.MaxPath long and without a control character.
func isFolder(dir string) bool {
	if len(dir) > scratch.MaxPath || !utf8.ValidString(dir) || strings.ContainsFunc(dir, unicode.IsControl) || dir != filepath.Clean(dir) {
		return false
	}
	for _, s := range spaces {
		if s.Owns(dir) {
			return true
		}
	}
	return false
}

// facts are what the reads of one member said: its marker, or that the
// kernel hides its environment, and its working directory ("" for a member
// without the marker, whose directory is not asked for).
type facts struct {
	env    Env
	hidden bool
	cwd    string
}

// proof is what prove found of a group: the folder and the pull request its
// proven members carry, and how many hidden members it accepted by
// parentage.
type proof struct {
	Env
	accepted int
}

// Of a group's members at most hiddenPercent, or hiddenFew when that is more,
// may be accepted by parentage; the others carry the marker themselves. The
// few are the shells around a small group: two large processes under zsh.
const (
	hiddenPercent = 10
	hiddenFew     = 3
)

// prove is the ownership proof of a group's live members, all of them. Two
// facts must hold for each. The marker: it is this user's process and
// carries one same scratch folder (proven), or the kernel hides its
// environment and parentage ties it to a proven one (tie), which holds for a
// few at most (hiddenPercent, hiddenFew). And the place: it works in that folder or in
// the checkout the folder was made for (inPane), because an environment is
// inherited by everything a marked process ever starts, a gpg-agent or a
// terminal's server among them.
//
// known holds the facts read before and gets the new ones. A member that
// ended since the list was read is passed over; when all did, the error is
// errGone. Any other error names every member that is not proven, by pid and
// program alone. The proof returned with an error holds what was found so
// far. It ends early once ctx does.
//
// folder is the marker that the members must carry, "" for the first
// proven one's. found gets the first refusal as soon as it is certain: one
// member is enough, whatever becomes of the reads of the others (bounded).
func (g *Guard) prove(ctx context.Context, live []Proc, folder string, known map[ident]facts, found func(error)) (proof, error) {
	pr := proof{Env: Env{Folder: folder}}
	at := g.inPane(folder)
	var bad unproven
	refuse := func(reason string, p Proc) {
		if bad.add(reason, p); len(bad.reasons) == 1 && len(bad.by[reason]) == 1 {
			found(bad.err())
		}
	}
	place := func(p Proc) {
		if !at(known[p.ident()].cwd) {
			refuse("works outside the pane's checkout", p)
		}
	}
	var present, hidden, proven, unplaced []Proc
	for _, p := range live {
		if ctx.Err() != nil {
			return pr, ctx.Err()
		}
		if p.UID != g.uid {
			present = append(present, p)
			refuse("another user's", p)
			continue
		}
		f, ok := known[p.ident()]
		if !ok {
			var gone bool
			var err error
			if f, gone, err = g.factsOf(p); gone {
				continue
			} else if err != nil {
				present = append(present, p)
				refuse(err.Error(), p)
				continue
			}
			known[p.ident()] = f
		}
		present = append(present, p)
		switch {
		case f.hidden:
			hidden = append(hidden, p)
			if pr.Folder == "" {
				unplaced = append(unplaced, p)
			} else {
				place(p)
			}
		case f.env.Folder == "":
			refuse(noMarker, p)
		case f.env.Folder == noFolder:
			refuse("a marker that is no scratch folder of magnum's", p)
		case pr.Folder != "" && f.env.Folder != pr.Folder:
			refuse("the marker of another folder", p)
		default:
			if pr.Folder == "" {
				at = g.inPane(f.env.Folder)
			}
			if len(proven) == 0 {
				pr.Env = f.env
			} else if f.env.PR != pr.PR {
				pr.PR = ""
			}
			proven = append(proven, p)
			place(p)
		}
	}
	if len(present) == 0 {
		return pr, errGone
	}
	if len(bad.by[noMarker])+len(hidden) == len(present) && len(hidden) < len(present) {
		return pr, errNotOurs
	}
	accepted, untied := tie(present, hidden, proven)
	pr.accepted = len(accepted)
	for _, p := range untied {
		refuse("no environment shown and no tie to a proven member", p)
	}
	for _, p := range unplaced {
		place(p)
	}
	if err := bad.err(); err != nil {
		return pr, err
	}
	if n := len(accepted); len(proven) == 0 || n > hiddenFew && n*100 > len(present)*hiddenPercent {
		return pr, fmt.Errorf("%d of %d members show no environment, over %d%% and more than %d", n, len(present), hiddenPercent, hiddenFew)
	}
	return pr, nil
}

// noMarker is the reason of a member whose environment is shown and names no
// scratch folder.
const noMarker = "no marker of magnum's"

// inPane is the check of a working directory against the pane of folder: it
// is in the folder, or it or a directory above it is the checkout the folder
// was made for, whose path and role give the folder's id (scratch.ID, as
// scratch.Space.Dir makes it). The kernel gives the real path of a working
// directory, so a checkout that the config names through a symlink only ever
// gives "outside": no stop. Each distinct directory is checked once.
func (g *Guard) inPane(folder string) func(cwd string) bool {
	seen := map[string]bool{}
	id := filepath.Base(folder)
	return func(cwd string) bool {
		in, ok := seen[cwd]
		if ok {
			return in
		}
		defer func() { seen[cwd] = in }()
		if folder == "" || !filepath.IsAbs(cwd) {
			return false
		}
		if in = cwd == folder || strings.HasPrefix(cwd, folder+"/"); in {
			return in
		}
		for d := filepath.Clean(cwd); filepath.Dir(d) != d; d = filepath.Dir(d) {
			if in = slices.ContainsFunc(g.roles, func(role string) bool { return scratch.ID(d, role) == id }); in {
				return in
			}
		}
		return false
	}
}

// factsOf reads p's environment, and its working directory unless it has no
// marker, twice when a read fails: a process may be between two programs
// (exec). gone says that p ended meanwhile. A failed read is never "hidden".
func (g *Guard) factsOf(p Proc) (f facts, gone bool, err error) {
	for range 2 {
		if f, err = g.readFacts(p.PID); err == nil {
			return f, false, nil
		}
		alive, lerr := g.alive(p)
		if lerr != nil {
			return facts{}, false, fmt.Errorf("its group cannot be read (%w)", lerr)
		}
		if !alive {
			return facts{}, true, nil
		}
	}
	return facts{}, false, err
}

func (g *Guard) readFacts(pid int) (facts, error) {
	e, err := g.read.Env(pid)
	f := facts{env: e, hidden: errors.Is(err, ErrHidden)}
	switch {
	case err != nil && !f.hidden:
		return facts{}, fmt.Errorf("an environment that cannot be read (%w)", err)
	case !f.hidden && (e.Folder == "" || e.Folder == noFolder):
		return f, nil
	}
	if f.cwd, err = g.read.Cwd(pid); err != nil {
		return facts{}, fmt.Errorf("a working directory that cannot be read (%w)", err)
	}
	return f, nil
}

// tie parts the hidden members of a group into those that parentage ties to
// its proven ones and the rest. A hidden member is accepted when its parent
// is proven or was accepted before it (it inherited that environment), or
// when it has children in the group and all of them are. It starts from the
// proven members alone and goes on until a pass accepts none, so every tie
// passes through hidden members only. live is the whole group.
func tie(live, hidden, proven []Proc) (accepted, untied []Proc) {
	children := map[int][]int{}
	for _, p := range live {
		children[p.PPID] = append(children[p.PPID], p.PID)
	}
	held := map[int]bool{} // the pids of the proven and the accepted
	for _, p := range proven {
		held[p.PID] = true
	}
	allHeld := func(pids []int) bool {
		return len(pids) > 0 && !slices.ContainsFunc(pids, func(pid int) bool { return !held[pid] })
	}
	for untied = hidden; ; {
		var rest []Proc
		for _, p := range untied {
			if held[p.PPID] || allHeld(children[p.PID]) {
				held[p.PID] = true
				accepted = append(accepted, p)
			} else {
				rest = append(rest, p)
			}
		}
		if len(rest) == len(untied) {
			return accepted, untied
		}
		untied = rest
	}
}

// maxUnproven bounds the members a warning names for each reason.
const maxUnproven = 6

// unproven collects the members that are not proven, by reason.
type unproven struct {
	reasons []string
	by      map[string][]Proc
}

func (u *unproven) add(reason string, p Proc) {
	if u.by == nil {
		u.by = map[string][]Proc{}
	}
	if u.by[reason] == nil {
		u.reasons = append(u.reasons, reason)
	}
	u.by[reason] = append(u.by[reason], p)
}

// err names the members ("not proven: no marker of magnum's: 5250 (node),
// 5251 (node)"), nil without one.
func (u *unproven) err() error {
	if len(u.reasons) == 0 {
		return nil
	}
	var out []string
	for _, r := range u.reasons {
		ps := u.by[r]
		var ids []string
		for _, p := range ps[:min(len(ps), maxUnproven)] {
			ids = append(ids, fmt.Sprintf("%d (%s)", p.PID, cleanName(p.Name)))
		}
		if more := len(ps) - maxUnproven; more > 0 {
			ids = append(ids, fmt.Sprintf("%d more", more))
		}
		out = append(out, r+": "+strings.Join(ids, ", "))
	}
	return fmt.Errorf("%w: %s", errUnproven, strings.Join(out, "; "))
}

// alive reports whether p still runs in its group: listed there with the
// same start and no zombie.
func (g *Guard) alive(p Proc) (bool, error) {
	ms, err := g.read.Group(p.PGID)
	if err != nil {
		return false, err
	}
	for _, m := range ms {
		if m.ident() == p.ident() {
			return !m.Zombie, nil
		}
	}
	return false, nil
}
