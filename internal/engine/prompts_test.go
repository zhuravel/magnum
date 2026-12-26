package engine

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/store/storetest"
	"github.com/zhuravel/magnum/prompts"
)

func TestPromptsLine(t *testing.T) {
	loaded := time.Date(2026, 10, 5, 9, 30, 0, 0, time.Local)
	tests := []struct {
		name     string
		loadedAt time.Time
		changed  int
		want     string
	}{
		{"no daemon recorded a load", time.Time{}, 0, ""},
		{"no daemon recorded a load, files changed", time.Time{}, 3, ""},
		{"nothing changed", loaded, 0, "loaded 2026-10-05 09:30"},
		{"one file changed", loaded, 1, "loaded 2026-10-05 09:30, 1 file changed on disk since"},
		{"two files changed", loaded, 2, "loaded 2026-10-05 09:30, 2 files changed on disk since"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := PromptsLine(tc.loadedAt, tc.changed); got != tc.want {
				t.Fatalf("PromptsLine(%v, %d) = %q, want %q", tc.loadedAt, tc.changed, got, tc.want)
			}
		})
	}
}

// promptsFile writes text to path (creating its directory).
func promptsFile(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func promptsRead(t *testing.T, path string) string {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// judgeSkill is the path the harness's judges name as their skill (the
// default, under the test home), checked to be one file.
func judgeSkill(t *testing.T, h *harness) string {
	t.Helper()
	src := ""
	for _, r := range h.cfg.Roles {
		if !r.Judge {
			continue
		}
		if p := config.SkillPath(r.Skill, h.layout); src == "" {
			src = p
		} else if p != src {
			t.Fatalf("judges name different skills: %s and %s", src, p)
		}
	}
	if src != h.layout.Skill() {
		t.Fatalf("judge skill = %q, want the default %q", src, h.layout.Skill())
	}
	return src
}

// judgePrompt is a prompt file name the judge uses (its nudge prompt) and
// the embedded default text of it.
func judgePrompt(t *testing.T, h *harness) (name, text string) {
	t.Helper()
	for _, r := range h.cfg.Roles {
		if r.Judge {
			name = r.PromptFile(config.PromptNudge)
			break
		}
	}
	text, ok := prompts.Read(name)
	if name == "" || !ok {
		t.Fatalf("judge nudge prompt %q has no embedded default", name)
	}
	return name, text
}

func TestLoadPromptsSnapshotsPromptsAndCopiesTheJudgeSkill(t *testing.T) {
	h := newHarness(t)
	skill := judgeSkill(t, h)
	promptsFile(t, skill, "# skill v1\n")
	for _, r := range h.cfg.FixRoles() { // the fix role's skill is copied too, and warns when it is missing
		promptsFile(t, config.SkillPath(r.Skill, h.layout), "# fix skill\n")
	}
	// What an earlier run left behind: this load starts the count again.
	h.e.setKV(h.ctx, KVPromptsChanged, "3")
	h.e.setKV(h.ctx, KVPromptsChangedFiles, "judge-nudge.md,"+skill)
	if h.cfg.PromptSnapshot() != nil {
		t.Fatal("a snapshot before the load")
	}

	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	snap := h.cfg.PromptSnapshot()
	if snap == nil {
		t.Fatal("loadPrompts installed no snapshot")
	}
	if !snap.LoadedAt.Equal(h.clock.Now()) || len(snap.Warnings) != 0 || snap.Files() == 0 {
		t.Fatalf("snapshot: loaded %v (now %v), warnings %q, %d files", snap.LoadedAt, h.clock.Now(), snap.Warnings, snap.Files())
	}
	v, ok := kvValue(h, KVPromptsLoadedAt)
	if at, err := store.ParseTime(v); !ok || err != nil || !at.Equal(h.clock.Now()) {
		t.Fatalf("%s = %q (set %v, err %v), want %v", KVPromptsLoadedAt, v, ok, err, h.clock.Now())
	}
	for _, key := range []string{KVPromptsChanged, KVPromptsChangedFiles} {
		if v, ok := kvValue(h, key); ok {
			t.Fatalf("%s = %q after a load, want it cleared", key, v)
		}
	}

	// The judge reads the copy taken at the load, not the file.
	first := h.cfg.SkillFile(skill)
	if first == skill || filepath.Base(first) != config.SkillCopyName ||
		!strings.HasPrefix(first, SkillCopyDir(h.layout.State())+string(filepath.Separator)) {
		t.Fatalf("SkillFile(%s) = %q, want a copy under %s", skill, first, SkillCopyDir(h.layout.State()))
	}
	if got := promptsRead(t, first); got != "# skill v1\n" {
		t.Fatalf("skill copy = %q", got)
	}
	promptsFile(t, skill, "# skill v2, edited later\n")
	if got := h.cfg.SkillFile(skill); got != first || promptsRead(t, got) != "# skill v1\n" {
		t.Fatalf("after an edit SkillFile = %q (%q), want the first copy as it was", got, promptsRead(t, got))
	}

	// The next load (a restart) takes the edited skill.
	h.advance(time.Hour)
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	second := h.cfg.SkillFile(skill)
	if second == first || promptsRead(t, second) != "# skill v2, edited later\n" {
		t.Fatalf("after the second load SkillFile = %q (%q), want a copy of v2 next to %s", second, promptsRead(t, second), first)
	}
	v, _ = kvValue(h, KVPromptsLoadedAt)
	if at, err := store.ParseTime(v); err != nil || !at.Equal(h.clock.Now()) {
		t.Fatalf("%s = %q, want the second load time %v", KVPromptsLoadedAt, v, h.clock.Now())
	}
}

func TestLoadPromptsServesAPromptFromTheSnapshotNotTheDisk(t *testing.T) {
	h := newHarness(t)
	name, text := judgePrompt(t, h)
	path := filepath.Join(h.cfg.Pipeline.PromptsDir, name)
	promptsFile(t, path, text+"\nLoaded wording.\n")
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	promptsFile(t, path, text+"\nEdited wording.\n")
	p, err := h.cfg.ResolvePrompt(name)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Text, "Loaded wording.") || strings.Contains(p.Text, "Edited wording.") {
		t.Fatalf("%s resolves to the edited file, want the text loaded at startup", name)
	}
}

func TestLoadPromptsWithoutASkillFileWarnsAndKeepsThePath(t *testing.T) {
	h := newHarness(t) // the test home has no skills/magnum-review/SKILL.md
	skill := judgeSkill(t, h)
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatalf("a missing skill file must not stop the daemon: %v", err)
	}
	snap := h.cfg.PromptSnapshot()
	if snap == nil || len(snap.Warnings) == 0 {
		t.Fatalf("snapshot %+v, want a warning about the missing skill", snap)
	}
	if got := h.cfg.SkillFile(skill); got != skill {
		t.Fatalf("SkillFile = %q, want the configured path %q", got, skill)
	}
	if _, ok := kvValue(h, KVPromptsLoadedAt); !ok {
		t.Fatalf("%s not set", KVPromptsLoadedAt)
	}
}

func TestLoadPromptsInADryRunCopiesNoSkill(t *testing.T) {
	h := newHarness(t, func(h *harness) { h.d.DryRun = true })
	skill := judgeSkill(t, h)
	promptsFile(t, skill, "# skill\n")
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	if h.cfg.PromptSnapshot() == nil {
		t.Fatal("a dry run still takes the prompt snapshot")
	}
	if got := h.cfg.SkillFile(skill); got != skill {
		t.Fatalf("SkillFile = %q, want the configured path %q in a dry run", got, skill)
	}
	if _, err := os.Stat(SkillCopyDir(h.layout.State())); !os.IsNotExist(err) {
		t.Fatalf("a dry run wrote %s (err %v)", SkillCopyDir(h.layout.State()), err)
	}
}

func TestLoadPromptsRefusesAPromptThatDoesNotRender(t *testing.T) {
	h := newHarness(t)
	name, _ := judgePrompt(t, h)
	promptsFile(t, filepath.Join(h.cfg.Pipeline.PromptsDir, name), "{{ .NoSuchField }}\n")
	err := h.e.loadPrompts(h.ctx)
	if err == nil || !strings.Contains(err.Error(), name) {
		t.Fatalf("loadPrompts = %v, want an error naming %s", err, name)
	}
	if _, ok := kvValue(h, KVPromptsLoadedAt); ok {
		t.Fatalf("%s set although the load failed", KVPromptsLoadedAt)
	}
}

// promptChangeEvents lists the daemon.prompts_changed events since start,
// oldest first (they have no subject, so no subject query finds them).
func promptChangeEvents(t *testing.T, h *harness, start time.Time) []store.Event {
	t.Helper()
	rows, err := h.st.DB().QueryContext(h.ctx,
		`SELECT level, subject, message, data_json FROM events WHERE kind = ? AND at >= ? ORDER BY id`,
		"daemon.prompts_changed", store.FormatTime(start))
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var evs []store.Event
	for rows.Next() {
		var ev store.Event
		var data *string
		if err := rows.Scan(&ev.Level, &ev.Subject, &ev.Message, &data); err != nil {
			t.Fatal(err)
		}
		if data != nil {
			ev.Data = json.RawMessage(*data)
		}
		evs = append(evs, ev)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return evs
}

func TestNotePromptChangesRecordsWhatDiffersAndClearsItOnRevert(t *testing.T) {
	h := newHarness(t)
	start := h.clock.Now()
	skill := judgeSkill(t, h)
	name, text := judgePrompt(t, h)
	promptPath := filepath.Join(h.cfg.Pipeline.PromptsDir, name)
	promptsFile(t, skill, "# skill v1\n")
	promptsFile(t, promptPath, text+"\nLoaded wording.\n") // a disk prompt, not the embedded default
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	wantKV := func(count string, files ...string) {
		t.Helper()
		slices.Sort(files)
		gotCount, okCount := kvValue(h, KVPromptsChanged)
		gotFiles, okFiles := kvValue(h, KVPromptsChangedFiles)
		if count == "" {
			if okCount || okFiles {
				t.Fatalf("%s = %q, %s = %q, want both unset", KVPromptsChanged, gotCount, KVPromptsChangedFiles, gotFiles)
			}
			return
		}
		if gotCount != count || gotFiles != strings.Join(files, ",") {
			t.Fatalf("%s = %q, %s = %q, want %q and %q", KVPromptsChanged, gotCount, KVPromptsChangedFiles, gotFiles, count, strings.Join(files, ","))
		}
	}

	// Nothing differs: nothing recorded.
	h.e.notePromptChanges(h.ctx)
	wantKV("")
	if evs := promptChangeEvents(t, h, start); len(evs) != 0 {
		t.Fatalf("daemon.prompts_changed events with nothing changed: %+v", evs)
	}

	// A prompt edited on disk.
	promptsFile(t, promptPath, text+"\nEdited wording, longer than before.\n")
	h.e.notePromptChanges(h.ctx)
	wantKV("1", name)
	evs := promptChangeEvents(t, h, start)
	if len(evs) != 1 || evs[0].Subject != nil || evs[0].Level != "info" || !strings.Contains(evs[0].Message, name) {
		t.Fatalf("daemon.prompts_changed events: %+v", evs)
	}
	var data struct{ Files []string }
	if err := json.Unmarshal(evs[0].Data, &data); err != nil || !slices.Equal(data.Files, []string{name}) {
		t.Fatalf("event data %s: files %v, err %v", evs[0].Data, data.Files, err)
	}

	// The same set again is not another event.
	h.e.notePromptChanges(h.ctx)
	h.e.notePromptChanges(h.ctx)
	wantKV("1", name)
	if evs := promptChangeEvents(t, h, start); len(evs) != 1 {
		t.Fatalf("daemon.prompts_changed events after repeating the same set: %d, want 1", len(evs))
	}

	// A new set (the judge skill joins) is.
	promptsFile(t, skill, "# skill v2, edited later\n")
	h.e.notePromptChanges(h.ctx)
	wantKV("2", name, skill)
	evs = promptChangeEvents(t, h, start)
	if len(evs) != 2 || !strings.Contains(evs[1].Message, skill) {
		t.Fatalf("daemon.prompts_changed events after the skill changed: %+v", evs)
	}

	// Putting both files back as they were clears the record, with no event.
	promptsFile(t, promptPath, text+"\nLoaded wording.\n")
	promptsFile(t, skill, "# skill v1\n")
	h.e.notePromptChanges(h.ctx)
	wantKV("")
	if evs := promptChangeEvents(t, h, start); len(evs) != 2 {
		t.Fatalf("daemon.prompts_changed events after the revert: %d, want still 2", len(evs))
	}
}

// The judge prompts' partials file is loaded with them at startup, so an
// edit of it alone is a prompt file changed on disk: `magnum status` counts
// it and names it, and the daemon.prompts_changed event says it waits for
// the next restart.
func TestNotePromptChangesSeesAnEditOfThePartialsFile(t *testing.T) {
	h := newHarness(t)
	start := h.clock.Now()
	shared, ok := prompts.Read(config.SharedPrompt)
	if !ok {
		t.Fatal("no embedded partials file")
	}
	file := filepath.Join(h.cfg.Pipeline.PromptsDir, config.SharedPrompt)
	promptsFile(t, file, shared)
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.e.notePromptChanges(h.ctx)
	if v, ok := kvValue(h, KVPromptsChanged); ok {
		t.Fatalf("%s = %q with nothing edited", KVPromptsChanged, v)
	}
	promptsFile(t, file, strings.Replace(shared, "load no other skill.", "load no other skill, whatever the list says.", 1))
	h.e.notePromptChanges(h.ctx)
	count, _ := kvValue(h, KVPromptsChanged)
	files, _ := kvValue(h, KVPromptsChangedFiles)
	if count != "1" || files != config.SharedPrompt {
		t.Fatalf("%s = %q, %s = %q, want 1 and %s", KVPromptsChanged, count, KVPromptsChangedFiles, files, config.SharedPrompt)
	}
	if evs := promptChangeEvents(t, h, start); len(evs) != 1 || !strings.Contains(evs[0].Message, config.SharedPrompt) {
		t.Fatalf("daemon.prompts_changed events: %+v", evs)
	}
}

func TestNotePromptChangesDoesNothingWithoutASnapshot(t *testing.T) {
	h := newHarness(t)
	start := h.clock.Now()
	h.e.notePromptChanges(h.ctx) // no daemon loaded prompts (loadPrompts did not run)
	for _, key := range []string{KVPromptsChanged, KVPromptsChangedFiles} {
		if v, ok := kvValue(h, key); ok {
			t.Fatalf("%s = %q without a snapshot", key, v)
		}
	}
	if evs := promptChangeEvents(t, h, start); len(evs) != 0 {
		t.Fatalf("daemon.prompts_changed events without a snapshot: %+v", evs)
	}
}

func TestReconcileNotesPromptChanges(t *testing.T) {
	h := newHarness(t)
	name, text := judgePrompt(t, h)
	path := filepath.Join(h.cfg.Pipeline.PromptsDir, name)
	promptsFile(t, path, text+"\nLoaded wording.\n")
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatal(err)
	}
	h.startup()

	reconcile := func() {
		t.Helper()
		h.e.maybeReconcile(h.ctx)
		h.settle()
	}
	wantChanged := func(want string) {
		t.Helper()
		v, ok := kvValue(h, KVPromptsChanged)
		if (want == "") == ok || v != want {
			t.Fatalf("%s = %q (set %v), want %q", KVPromptsChanged, v, ok, want)
		}
	}

	// The start-up reconcile has just run: an edit waits for the next one.
	promptsFile(t, path, text+"\nEdited wording, longer than before.\n")
	reconcile()
	wantChanged("")
	h.advance(h.cfg.Daemon.ReconcileInterval.Duration)
	reconcile()
	wantChanged("1")

	// Between reconciles the record is not looked at again.
	promptsFile(t, path, text+"\nLoaded wording.\n")
	reconcile()
	wantChanged("1")
	h.advance(h.cfg.Daemon.ReconcileInterval.Duration)
	reconcile()
	wantChanged("")
}

// A round of a pool repository's PR carries the repository's readiness step
// (prepare, ready and their timeout from the [[pool]], each replaced by what
// the [[repo]] block sets) and the pool's env for the slot.
func TestRoundCarriesTheReadinessPlanAndThePoolEnv(t *testing.T) {
	storetest.Parallel(t)
	tests := []struct {
		name        string
		mod         func(c *config.Config)
		wantPrepare []string
		wantReady   []string
		wantTimeout time.Duration
	}{
		{"nothing configured", func(*config.Config) {}, nil, nil, config.DefaultReadyTimeout},
		{"the pool's commands and timeout", func(c *config.Config) {
			p := &c.Pools[0]
			p.Prepare, p.Ready = []string{"bin/prepare --quick", "bin/seed"}, []string{"bin/ready"}
			p.ReadyTimeout = config.Duration{Duration: 90 * time.Second}
		}, []string{"bin/prepare --quick", "bin/seed"}, []string{"bin/ready"}, 90 * time.Second},
		{"a [[repo]] block replaces what it sets", func(c *config.Config) {
			p := &c.Pools[0]
			p.Prepare, p.Ready = []string{"bin/prepare"}, []string{"bin/ready"}
			p.ReadyTimeout = config.Duration{Duration: 90 * time.Second}
			c.Repos = append(c.Repos, config.Repo{Repo: "talkable/talkable", Ready: []string{"bin/ready-repo"},
				ReadyTimeout: config.Duration{Duration: 2 * time.Minute}})
		}, []string{"bin/prepare"}, []string{"bin/ready-repo"}, 2 * time.Minute},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(h *harness) { tc.mod(h.cfg) })
			h.reviewedPR(2, "b1")
			ins := h.rd.all()
			if len(ins) != 1 {
				t.Fatalf("rounds: %d", len(ins))
			}
			rd := ins[0].Readiness
			if !slices.Equal(rd.Prepare, tc.wantPrepare) || !slices.Equal(rd.Ready, tc.wantReady) || rd.Timeout != tc.wantTimeout {
				t.Fatalf("readiness = prepare %q ready %q timeout %v, want %q %q %v", rd.Prepare, rd.Ready, rd.Timeout,
					tc.wantPrepare, tc.wantReady, tc.wantTimeout)
			}
			// The pool's env with {slot} filled in: the commands run as the slot's own setup does.
			if want := map[string]string{"WT_BRANCH": "review1"}; !maps.Equal(rd.Env, want) {
				t.Fatalf("readiness env = %v, want %v", rd.Env, want)
			}
		})
	}
}

// The readiness step runs the pool's reset_db before the reviewers only when
// the slot's databases carry another schema than the checkout's
// (Slots.CheckSchema): a PR that changes the schema on a slot that carries
// the base one, or a slot whose schema is unknown. A checkout whose schema
// the databases carry already says why nothing runs. A pool without
// reset_db, or with reset_db_on_schema_change = false, never checks. A
// reload makes the slot's schema unknown until it passed (Loaded records
// the checkout's).
func TestRoundReloadsTheSchemaOnlyWhenTheSlotCarriesAnother(t *testing.T) {
	storetest.Parallel(t)
	reset := []string{"bin/rails db:schema:load", "RAILS_ENV=test bin/rails db:schema:load"}
	off := false
	tests := []struct {
		name     string
		change   bool
		recorded string // the slot's schema_fp before the round ("" = unknown)
		mod      func(p *config.Pool)
		want     []string
		note     string
	}{
		{"the PR changes the schema", true, "base", func(p *config.Pool) { p.ResetDB = reset }, reset,
			"reloading the schema: its databases carry the schema of 0a1b2c3"},
		{"the PR keeps the schema the slot carries", false, "base", func(p *config.Pool) { p.ResetDB = reset }, nil,
			"schema unchanged since 0a1b2c3: no reset"},
		{"the slot's schema is unknown", false, "", func(p *config.Pool) { p.ResetDB = reset }, reset,
			"reloading the schema: the schema its databases carry is unknown"},
		{"the pool has no reset_db", true, "base", func(*config.Pool) {}, nil, ""},
		{"reset_db_on_schema_change = false", true, "base", func(p *config.Pool) {
			p.ResetDB, p.ResetDBOnSchemaChange = reset, &off
		}, nil, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(h *harness) {
				p := &h.cfg.Pools[0]
				p.SchemaPaths, p.Prepare = []string{"db/"}, []string{"bin/rails db:test:prepare"}
				tc.mod(p)
				h.sl.schemaChange = tc.change
			})
			if tc.recorded != "" {
				if err := h.sl.setSchema(h.ctx, h.slot("review1").ID, tc.recorded, "0a1b2c3d4e5f"); err != nil {
					t.Fatal(err)
				}
			}
			h.reviewedPR(2, "b1")
			ins := h.rd.all()
			if len(ins) != 1 {
				t.Fatalf("rounds: %d", len(ins))
			}
			rd := ins[0].Readiness
			if !slices.Equal(rd.ResetDB, tc.want) || !slices.Equal(rd.Prepare, []string{"bin/rails db:test:prepare"}) || rd.SchemaNote != tc.note {
				t.Fatalf("readiness = reset_db %q prepare %q note %q, want reset_db %q note %q", rd.ResetDB, rd.Prepare, rd.SchemaNote, tc.want, tc.note)
			}
			// The reset has the release's budget, apart from ready_timeout.
			if tc.want != nil && (rd.ResetDBTimeout != slots.ResetDBTimeout || rd.Timeout != config.DefaultReadyTimeout) {
				t.Fatalf("budgets = reset_db %s ready %s, want %s and %s", rd.ResetDBTimeout, rd.Timeout, slots.ResetDBTimeout, config.DefaultReadyTimeout)
			}
			if want := map[string]string{"WT_BRANCH": "review1"}; !maps.Equal(rd.Env, want) {
				t.Fatalf("readiness env = %v, want %v", rd.Env, want)
			}
			switch sl := h.slot("review1"); {
			case tc.want != nil && (sl.SchemaFP != nil || rd.Loaded == nil):
				t.Fatalf("before the reload passed: schema_fp %v, Loaded set %v; want unknown and set", deref(sl.SchemaFP), rd.Loaded != nil)
			case tc.want == nil && (deref(sl.SchemaFP) != tc.recorded || rd.Loaded != nil):
				t.Fatalf("no reload: schema_fp %q, Loaded set %v; want %q kept", deref(sl.SchemaFP), rd.Loaded != nil, tc.recorded)
			}
			if tc.want != nil {
				rd.Loaded(h.ctx) // the pipeline's call once every reset_db command passed
				if want := map[bool]string{true: "pr", false: "base"}[tc.change]; deref(h.slot("review1").SchemaFP) != want {
					t.Fatalf("recorded schema_fp = %q, want %q", deref(h.slot("review1").SchemaFP), want)
				}
			}
			if strings.HasPrefix(tc.note, "schema unchanged") && !h.hasEvent("slot:review1", "slot.schema_unchanged") {
				t.Fatal("no slot.schema_unchanged event")
			}
		})
	}
}

// A round whose schema reset failed is counted for its slot
// (Slots.ResetFailed, which breaks the slot at its release after two rounds
// in a row): from 2026-10-19, 11 rounds in three slots failed the same
// reset_db and nothing told the operator. Each failure is a
// slot.schema_reset_failed event, and the second in a row toasts once,
// with the cause and the repair; a third adds no toast. A reset that passed
// between two failures starts the count again.
func TestTheSecondRoundWhoseSchemaResetFailsToastsTheRepair(t *testing.T) {
	storetest.Parallel(t)
	const cause = "ActiveRecord::NoDatabaseError: Unknown database 'talkable_development__review1'"
	for _, tc := range []struct {
		name   string
		passes []bool // each round's reset
		toasts int
	}{
		{"three failures in a row", []bool{false, false, false}, 1},
		{"a pass between two failures", []bool{false, true, false}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(h *harness) {
				p := &h.cfg.Pools[0]
				p.SchemaPaths, p.ResetDB = []string{"db/"}, []string{"bin/rails db:schema:load"}
			})
			for i, passes := range tc.passes {
				if i == 0 {
					h.reviewedPR(2, "b1")
				} else {
					head := fmt.Sprintf("b%d", i+1)
					h.push(2, head)
					h.reviewTo(2, head)
				}
				ins := h.rd.all()
				if len(ins) != i+1 {
					t.Fatalf("round %d: %d rounds ran", i+1, len(ins))
				}
				rd := ins[i].Readiness
				if rd.ResetFailed == nil || rd.Loaded == nil {
					t.Fatalf("round %d reloads the schema without ResetFailed and Loaded", i+1)
				}
				if passes { // the pipeline's calls
					rd.Loaded(h.ctx)
					h.sl.mu.Lock()
					h.sl.schemaChange = true // the next push changes the schema: its round reloads
					h.sl.mu.Unlock()
				} else {
					rd.ResetFailed(h.ctx, cause)
				}
			}
			h.e.toastWG.Wait()
			var toasts []string
			for _, s := range h.nh.all() {
				if strings.Contains(s, "schema reset") {
					toasts = append(toasts, s)
				}
			}
			if len(toasts) != tc.toasts {
				t.Fatalf("toasts = %q, want %d", toasts, tc.toasts)
			}
			want := "slot review1: the schema reset failed in two rounds (" + cause + "); it breaks at its release, then `magnum slots repair review1`"
			if tc.toasts == 1 && !strings.Contains(toasts[0], want) {
				t.Fatalf("toast = %q, want %q", toasts[0], want)
			}
			failed := len(tc.passes) - len(slices.DeleteFunc(slices.Clone(tc.passes), func(p bool) bool { return !p }))
			if got := len(h.events("slot.schema_reset_failed")); got != failed {
				t.Fatalf("slot.schema_reset_failed events = %d, want %d, one per failed round", got, failed)
			}
		})
	}
}

func TestRoundCarriesThePerPRWorktreeEnvForReadiness(t *testing.T) {
	h := newHarness(t, withExampleWatch, func(h *harness) {
		h.cfg.Repos = append(h.cfg.Repos, config.Repo{Repo: "example/notes", Prepare: []string{"bin/prepare"}, Ready: []string{"bin/ready"},
			Env: map[string]string{"MAIN": "{clone}", "DATABASE_NAME": "notes_{slug}"}})
	})
	reviewedExamplePR(h, 2, "y1")
	ins := h.rd.all()
	if len(ins) != 1 {
		t.Fatalf("rounds: %d", len(ins))
	}
	rd := ins[0].Readiness
	if !slices.Equal(rd.Prepare, []string{"bin/prepare"}) || !slices.Equal(rd.Ready, []string{"bin/ready"}) || rd.Timeout != config.DefaultReadyTimeout {
		t.Fatalf("readiness = prepare %q ready %q timeout %v", rd.Prepare, rd.Ready, rd.Timeout)
	}
	if rd.Env["WT_BRANCH"] != "magnum-pr-2" || rd.Env["MAIN"] != "/tmp/main" || rd.Env["DATABASE_NAME"] != "notes_magnum-pr-2" {
		t.Fatalf("readiness env = %v, want the per-PR worktree env (WT_BRANCH=magnum-pr-2 and the [[repo]] env rendered)", rd.Env)
	}
}

// With [operator] off its prompt is no part of the snapshot: a missing file
// stops no daemon and a changed one is no news. On, it is loaded.
func TestTheOperatorPromptIsLoadedOnlyWhenItIsOn(t *testing.T) {
	h := newHarness(t)
	h.cfg.Operator.Prompt = "gone.md"
	if err := h.e.loadPrompts(h.ctx); err != nil {
		t.Fatalf("off, without its file: %v", err)
	}
	h.e.notePromptChanges(h.ctx)
	if v, ok := h.kvOf(KVPromptsChangedFiles); ok && v != "" {
		t.Errorf("off, changed files %q", v)
	}
	h.cfg.Operator.Enabled = true
	if err := h.e.loadPrompts(h.ctx); err == nil {
		t.Error("on, a missing prompt passed")
	}
}
