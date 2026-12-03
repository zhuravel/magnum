package staging

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zhuravel/magnum/internal/fsx"
)

// journalVersion is the version of an effect's journal file; a file of
// another version is not read (Effects and Step pass it over).
const journalVersion = 1

// maxJournal bounds the journal file a read takes.
const maxJournal = 1 << 20

// idRe is an effect's id: <env>-<pr>-<time>-<random>, a file name and a ref
// component.
var idRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,95}$`)

// validID reports whether id is an effect id (newID's form).
func validID(id EffectID) bool { return idRe.MatchString(string(id)) }

// newID is a new effect's id: the env, the PR, the time and 4 random bytes.
func newID(env string, number int, now time.Time) EffectID {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return EffectID(env + "-" + strconv.Itoa(number) + "-" + now.UTC().Format("20060102t150405") + "-" + hex.EncodeToString(b))
}

// journal is an effect's state, the source of truth: Step resumes at its
// recorded step and phase. It holds shas, paths, times and the effect's own
// words, never PR text (the head branch it may hold is a validBranch name).
type journal struct {
	V  int      `json:"v"`
	ID EffectID `json:"id"`
	// Kind is the effect's kind: "" a deploy, KindCleanup the cleanup of a
	// stale resolution (cleanup.go), whose PR is its record's deployed PR.
	Kind  string `json:"kind,omitempty"`
	Repo  string `json:"repo"`
	Env   Env    `json:"env"`
	PR    PR     `json:"pr"`
	By    string `json:"by"`
	Step  string `json:"step"`
	Phase string `json:"phase,omitempty"` // the step's: "" (not begun), begin or fail
	State string `json:"state"`
	Why   string `json:"why,omitempty"`
	// The operator's plan: the tip, the migrations it adds, the ones it
	// changes without adding them (PlanEdits) and the workflow change they
	// saw and confirmed.
	PlanTip        string    `json:"plan_tip"`
	PlanMigrations []string  `json:"plan_migrations,omitempty"`
	PlanEdits      []string  `json:"plan_migration_edits,omitempty"`
	PlanWorkflows  bool      `json:"plan_workflows,omitempty"`
	PlanAt         time.Time `json:"plan_at"`
	// Tip is the tip the merge is made on; Remerges counts the merges again
	// after it moved (verify's and push's); Try is 1 + Remerges.
	Tip      string `json:"tip,omitempty"`
	Remerges int    `json:"remerges,omitempty"`
	// MergeTree is merge-tree's result on Tip; Conflicts its conflicted
	// paths, at most maxStored of Conflicted; Merge the merge commit, clean or
	// resolved.
	MergeTree  string   `json:"merge_tree,omitempty"`
	Conflicts  []string `json:"conflicts,omitempty"`
	Conflicted int      `json:"conflicted,omitempty"`
	Merge      string   `json:"merge,omitempty"`
	// Job is the resolver's running job, started at JobAt; Resolves counts
	// its tries.
	Job      string    `json:"job,omitempty"`
	JobAt    time.Time `json:"job_at"`
	Resolves int       `json:"resolves,omitempty"`
	// Held: the mirror may hold one of the effect's refs (mergeRef,
	// resolvedRef); they go when it ends.
	Held bool `json:"held,omitempty"`
	// Fails counts the step's failures in a row, the first at FailingSince;
	// RetryAt is when the step tries again (retryWaits), and failBudget
	// after FailingSince the next failure ends the effect.
	Fails        int       `json:"fails,omitempty"`
	FailingSince time.Time `json:"failing_since"`
	RetryAt      time.Time `json:"retry_at"`
	// BusyAt is the last try of a run of waits for the mirror's flock (zero
	// = none runs); BusyFor sums the tries' waits, each its own wait or at
	// most busyGap since the try before (busyBudget caps the sum).
	BusyAt  time.Time     `json:"busy_at"`
	BusyFor time.Duration `json:"busy_for,omitempty"`
	// PushedAt is when the branch first held the merge.
	PushedAt time.Time `json:"pushed_at"`
	// RunURL is ci.yml's run on the merge; CIAt when watch let it go, CINote
	// why when it did not pass (cancelled, still running, none).
	RunURL string    `json:"run_url,omitempty"`
	CIAt   time.Time `json:"ci_at"`
	CINote string    `json:"ci_note,omitempty"`
	// Deploys is the last read of the env's deployments, with its ETag.
	Deploys *deployEntry `json:"deploys,omitempty"`
	// A cleanup's: its record (a file name in the records' directory), the
	// merge it cleans, the record's PRs, the paths its plan changes (Clean),
	// those it leaves to the operator (Needs: each path, why and where its
	// lines sit in the merge, never the lines), every stale path (Stale:
	// the paths whose lines ReadCleanup shows), and Await: it waits for the
	// operator's word (stale_cleanup = "ask"), in state needs you, until
	// ConfirmCleanup. The lines themselves stay in the record.
	Resolution string      `json:"resolution,omitempty"`
	Cleans     string      `json:"cleans,omitempty"`
	PRs        []int       `json:"prs,omitempty"`
	Clean      []cleanFile `json:"clean,omitempty"`
	Needs      []string    `json:"needs,omitempty"`
	Stale      []string    `json:"stale,omitempty"`
	Await      bool        `json:"await,omitempty"`
	// Pending is the outbox: the events of the writes that the client that
	// last wrote had not delivered, each with its write's Seq. They are
	// written with the state they record and delivered after the write, and
	// a later write by that client drops what it delivered; a crash, or
	// another client's load, delivers them again (at least once).
	Pending []pendingEvent `json:"pending,omitempty"`
	// Seq counts the journal's writes: a client that delivered a write's
	// events remembers its Seq.
	Seq     int       `json:"seq"`
	Started time.Time `json:"started"`
	Updated time.Time `json:"updated"`
}

// pendingEvent is an event a journal write records, for Deps.Event.
type pendingEvent struct {
	// Seq is the write that recorded it, Effect the effect as that write
	// left it (0 and none until the write).
	Seq    int    `json:"seq"`
	Effect Effect `json:"effect"`
	Step   string `json:"step"`
	Phase  string `json:"phase"`
	Text   string `json:"text"`
}

// live reports whether the effect still runs or waits: queued or running.
func (j *journal) live() bool { return j.State == EffectQueued || j.State == EffectRunning }

// effect is the journal as the screens see it.
func (j *journal) effect() Effect {
	e := Effect{ID: j.ID, Kind: j.Kind, Repo: j.Repo, Env: j.Env, PR: j.PR, By: j.By, Step: j.Step, State: j.State, Why: j.Why,
		Merge: j.Merge, RunURL: j.RunURL, Try: 1 + j.Remerges, Started: j.Started, Updated: j.Updated, Seq: j.Seq}
	if j.Kind == KindCleanup {
		e.Cleans, e.PRs, e.Await = j.Cleans, slices.Clone(j.PRs), j.Await
		for _, p := range j.Clean {
			e.Paths = append(e.Paths, p.Path)
		}
		e.CI = j.ciWords()
	}
	return e
}

// ciWords say how ci.yml ended on the effect's merge: "passed", the note
// watch kept (cancelled, still running, none), "failed", or "" before it.
func (j *journal) ciWords() string {
	switch {
	case j.CINote != "":
		return j.CINote
	case !j.CIAt.IsZero():
		return "passed"
	case j.State == EffectFailed && j.Step == StepWatch:
		return "failed"
	}
	return ""
}

// deploysDir is the journal directory beside the mirror at dir
// (<mirror_dir>/<owner>/<name>.git): <mirror_dir>/<owner>/<name>.deploys.
func deploysDir(dir string) string { return strings.TrimSuffix(dir, ".git") + ".deploys" }

// journalName is effect id's journal file in the deploys dir.
func journalName(id EffectID) string { return string(id) + ".json" }

// effectLockName is effect id's flock in the deploys dir, which each step,
// Cancel and a resumed Deploy hold while they read and write its journal.
func effectLockName(id EffectID) string { return string(id) + ".json.lock" }

// envLockName is the env's flock in the deploys dir: whoever holds it runs
// the env's one live effect.
func envLockName(env string) string { return env + ".lock" }

// dirLockName is the deploys dir's own flock, held while a Deploy checks
// the journals and writes its own, and while a claim picks the next effect:
// two Deploys of one PR and head never both start, and no claim sees half
// a Deploy. No env name holds a dot, so none is this.
const dirLockName = ".deploys.lock"

// idTail is what newID puts after the PR number: -<time>-<8 hex>.
var idTail = regexp.MustCompile(`-([0-9]+)-[0-9]{8}t[0-9]{6}-[0-9a-f]{8}$`)

// idOf parses an effect id into its env and PR number.
func idOf(id EffectID) (env string, number int, ok bool) {
	m := idTail.FindStringSubmatchIndex(string(id))
	if m == nil {
		return "", 0, false
	}
	n, err := strconv.Atoi(string(id)[m[2]:m[3]])
	return string(id)[:m[0]], n, err == nil
}

// openDeploys opens the deploys dir beside the mirror at dir, creating it
// when create (through an os.Root on the owner's dir, never above it).
func openDeploys(dir string, create bool) (*os.Root, error) {
	dd := deploysDir(dir)
	if create {
		owner, err := os.OpenRoot(filepath.Dir(dd))
		if err != nil {
			return nil, fmt.Errorf("the mirror's directory: %w", err)
		}
		err = owner.Mkdir(filepath.Base(dd), 0o700)
		owner.Close()
		if err != nil && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
	}
	return os.OpenRoot(dd)
}

// readJournal reads effect id's journal in root.
func readJournal(root *os.Root, id EffectID) (*journal, error) {
	data, err := fsx.ReadRegularIn(root, journalName(id), maxJournal)
	if err != nil {
		return nil, err
	}
	var j journal
	if err := json.Unmarshal(data, &j); err != nil {
		return nil, fmt.Errorf("effect %s: %w", id, err)
	}
	if j.V != journalVersion || j.ID != id {
		return nil, fmt.Errorf("effect %s: a journal of another build", id)
	}
	return &j, nil
}

// writeJournal writes j atomically.
func writeJournal(root *os.Root, j *journal) error {
	data, err := json.MarshalIndent(j, "", "  ")
	if err != nil {
		return err
	}
	return fsx.WriteFileAtomicIn(root, journalName(j.ID), data, 0o600)
}

// deployDirs lists the deploys dirs under mirror_dir root,
// <root>/<owner>/<name>.deploys, never through a symlink.
func deployDirs(root string) []string {
	var out []string
	owners, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	for _, o := range owners {
		if !o.IsDir() || !validPart(o.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(root, o.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if name, ok := strings.CutSuffix(e.Name(), ".deploys"); ok && e.IsDir() && validPart(name) {
				out = append(out, filepath.Join(root, o.Name(), e.Name()))
			}
		}
	}
	return out
}

// readJournals reads every journal in root, oldest first (Started, then
// id); a file it cannot read is passed over, and so is a directory it
// cannot list (listJournals tells that apart).
func readJournals(root *os.Root) []*journal {
	out, _ := listJournals(root)
	return out
}

// listJournals is readJournals, with the error of a directory it cannot
// list.
func listJournals(root *os.Root) ([]*journal, error) {
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return nil, err
	}
	var out []*journal
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".json")
		if !ok || !e.Type().IsRegular() || !validID(EffectID(name)) {
			continue
		}
		if j, err := readJournal(root, EffectID(name)); err == nil {
			out = append(out, j)
		}
	}
	slices.SortFunc(out, func(a, b *journal) int {
		if c := a.Started.Compare(b.Started); c != 0 {
			return c
		}
		return strings.Compare(string(a.ID), string(b.ID))
	})
	return out, nil
}

// flockIn opens name in root and takes its flock; wait false tries once
// (ok false when another holds it), else it polls at lockPoll as long as
// ctx.
func flockIn(ctx context.Context, root *os.Root, name string, wait bool) (f *os.File, ok bool, err error) {
	f, err = root.OpenFile(name, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, false, err
	}
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return f, true, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = f.Close()
			return nil, false, err
		}
		if !wait {
			_ = f.Close()
			return nil, false, nil
		}
		select {
		case <-ctx.Done():
			_ = f.Close()
			return nil, false, ctx.Err()
		case <-time.After(lockPoll):
		}
	}
}

// unflock releases f's flock and closes it.
func unflock(f *os.File) {
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}

// envLock is an env flock this client holds, for the effect it runs.
type envLock struct {
	f  *os.File
	id EffectID
}

// envKey is the key of the env flock of a deploys dir in Client.envLocks.
func envKey(dir, env string) string { return deploysDir(dir) + "\x00" + env }

// heldFor is the effect this client holds env's flock for, if any.
func (c *Client) heldFor(dir, env string) (EffectID, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, ok := c.envLocks[envKey(dir, env)]
	if !ok {
		return "", false
	}
	return l.id, true
}

// release lets env's flock go, when this client holds it.
func (c *Client) release(dir, env string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	k := envKey(dir, env)
	if l, ok := c.envLocks[k]; ok {
		unflock(l.f)
		delete(c.envLocks, k)
	}
}

// delivered records that this client delivered the events of effect id's
// journal up to write seq.
func (c *Client) delivered(id EffectID, seq int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sent[id] = max(c.sent[id], seq)
}

// sentUpTo is the highest write of id whose events this client delivered.
func (c *Client) sentUpTo(id EffectID) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sent[id]
}

// releaseAll lets every env flock of this client go (Close): the effects
// stay as their journals say, and another client resumes them.
func (c *Client) releaseAll() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for k, l := range c.envLocks {
		unflock(l.f)
		delete(c.envLocks, k)
	}
}
