package cli

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

const (
	rhServerData = "/home/magnum/.local/share/magnum"
	rhServerWork = "/home/magnum/work"
	rhServerMS   = "/home/magnum/.ms"
)

// serverCopy is a round trip up to the copy back: this install's
// registries (the Mac's) frozen in a snapshot, rehomed to the server, and
// written there (a session in a slot it revived at its own path, a learn
// proposal that waits for its gate, a push decision); then the reverse's
// arguments.
func serverCopy(t *testing.T) (h *rehomeHarness, task registry.Task, reverse []string) {
	t.Helper()
	h = newRehomeHarness(t, "", "")
	ctx := context.Background()
	var err error
	if task, err = h.reg.CreateTask(ctx, registry.Task{JiraKey: "PR-1", Kind: "bug", Repo: "talkable/talkable", Title: "t"}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.RecordDecision(ctx, registry.Decision{TaskID: task.ID, Kind: "ready_push", Choice: "push", HeadSHA: "h1",
		ReportHash: "r1", DiffHash: "d1"}); err != nil {
		t.Fatal(err)
	}
	frozen := filepath.Join(t.TempDir(), "frozen")
	if code := h.run("snapshot", frozen); code != 0 {
		t.Fatalf("snapshot: exit %d: %s", code, h.errb.String())
	}
	macWork := filepath.Join(h.home, "work")
	if code := h.run("rehome", "--from-data", h.layout.Data(), "--to-data", rhServerData, "--map", macWork+"="+rhServerWork,
		"--endpoint", rhEndpoint); code != 0 {
		t.Fatalf("forward: exit %d: %s", code, h.errb.String())
	}

	// The server's own work.
	if _, err := h.st.DB().ExecContext(ctx, "UPDATE slots SET state = ?, path = ? WHERE id = ?", store.SlotFree,
		rhServerWork+"/talkable.review1", h.slot.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateSession(ctx, store.Session{PRID: h.session.PRID, Role: store.RoleClaude, Cwd: new(rhServerWork + "/talkable.review1"),
		State: store.SessionParked, Env: map[string]string{"TMPDIR": rhServerMS + "/r/efgh5678", "MAGNUM_REPORT_DIR": rhServerData + "/reviews/1/r2"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := h.st.CreateLearnProposal(ctx, store.LearnProposalInput{Trigger: "evidence", BaseSHA: "b", Branch: "learn/1",
		State: store.LearnGating, Scratch: rhServerData + "/learn/scratch/1", RunDir: rhServerData + "/learn/runs/1"}); err != nil {
		t.Fatal(err)
	}
	if err := h.reg.RecordDecision(ctx, registry.Decision{TaskID: task.ID, Kind: "ready_push", Choice: "push", HeadSHA: "h2",
		ReportHash: "r2", DiffHash: "d2"}); err != nil {
		t.Fatal(err)
	}
	reverse = []string{"rehome", "--reverse", "--frozen", frozen, "--from-data", rhServerData, "--map", rhServerWork + "=" + macWork,
		"--map", rhServerMS + "=" + filepath.Join(h.home, ".ms"), "--endpoint", rhEndpoint}
	return h, task, reverse
}

// --verify checks the copy that comes back and writes nothing; the
// reverse then restores the Mac's own slot from the frozen registry over
// the row the server revived, moves the server's paths back by the maps,
// holds the learn proposal that would land by itself, and holds for the
// operator the push decision the server made after the frozen registry.
func TestRegistryRehomeReverseRestoresTheMacsRows(t *testing.T) {
	h, task, reverse := serverCopy(t)
	ctx := context.Background()
	verify := append([]string{reverse[0], "--verify"}, reverse[2:]...)
	if code := h.run(verify...); code != 0 || !strings.Contains(h.out.String(), "the copy passes the checks") {
		t.Fatalf("--verify: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	if sl, _ := h.st.SlotByID(ctx, h.slot.ID); sl.Path != rhServerWork+"/talkable.review1" {
		t.Fatalf("--verify wrote the slot: %s", sl.Path)
	}

	if code := h.run(reverse...); code != 0 {
		t.Fatalf("reverse: exit %d: %s%s", code, h.out.String(), h.errb.String())
	}
	macSlot := filepath.Join(h.home, "work", "talkable.review1")
	sl, _ := h.st.SlotByID(ctx, h.slot.ID)
	if sl.Path != macSlot || sl.State != store.SlotClaimed || store.Deref(sl.PRID) != h.session.PRID {
		t.Errorf("review1 = %s %s pr %v; want the frozen row", sl.Path, sl.State, sl.PRID)
	}
	if a, err := h.st.OpenAssignmentBySlot(ctx, h.slot.ID); err != nil || a.Path != macSlot {
		t.Errorf("review1's assignment = %+v, %v; want the frozen one open", a, err)
	}
	if cp, _ := h.ag.SlotByID(ctx, h.copySlot.ID); cp.State != store.SlotClaimed || cp.Path != filepath.Join(h.home, "work", "talkable.factory1") {
		t.Errorf("the copy = %s %s; want the frozen row", cp.State, cp.Path)
	}
	var cwd, tmp, lState string
	_ = h.st.DB().QueryRowContext(ctx, "SELECT cwd, json_extract(env_json, '$.TMPDIR') FROM sessions WHERE role = ?", store.RoleClaude).Scan(&cwd, &tmp)
	if cwd != macSlot || tmp != filepath.Join(h.home, ".ms", "r", "efgh5678") {
		t.Errorf("the server's session = %s, %s; want the Mac's paths", cwd, tmp)
	}
	_ = h.st.DB().QueryRowContext(ctx, "SELECT state FROM learn_proposals").Scan(&lState)
	if lState != store.LearnHeld {
		t.Errorf("learn proposal = %s, want held", lState)
	}
	ds, err := h.reg.Decisions(ctx, task.ID)
	if err != nil || len(ds) != 2 || ds[0].HeadSHA != "h1" || ds[1].HeadSHA != "" || ds[1].DiffHash != "" {
		t.Errorf("decisions = %+v, %v; want the server's held", ds, err)
	}
	if !strings.Contains(h.out.String(), "factory/factory.db:\n  decisions: 1 made after the frozen registry held for the operator") {
		t.Errorf("output:\n%s", h.out.String())
	}
}

// --verify refuses a copy with a trigger no migration makes, a path under
// none of this machine's roots, a variable magnum never writes into a pane
// and a value magnum would not write for a variable that runs code; each
// refusal names its row, and nothing is written.
func TestRegistryRehomeVerifyRefusals(t *testing.T) {
	for _, c := range []struct {
		name, plant string
		want        []string
	}{
		{"trigger", "CREATE TRIGGER planted AFTER INSERT ON kv BEGIN SELECT 1; END",
			[]string{"magnum.db: extra trigger planted (not as a fresh registry of this build)"}},
		{"view", "CREATE VIEW planted AS SELECT 1", []string{"magnum.db: extra view planted"}},
		{"path", "UPDATE runs SET report_path = '/srv/elsewhere/r1'",
			[]string{"runs.report_path of row 1 is /srv/elsewhere/r1, under none of this machine's roots"}},
		{"env key", `UPDATE sessions SET env_json = json_set(env_json, '$.BASH_ENV', '/tmp/x') WHERE id = 1`,
			[]string{"sessions.env_json of row 1: BASH_ENV is no variable magnum writes"}},
		{"env value", `UPDATE sessions SET env_json = json_set(env_json, '$.GIT_CONFIG_KEY_0', 'core.sshCommand') WHERE id = 1`,
			[]string{`GIT_CONFIG_KEY_0 can run code, and its value "core.sshCommand" is none this machine's magnum writes`}},
		{"env PATH", `UPDATE sessions SET env_json = json_set(env_json, '$.PATH', '/usr/bin:/home/magnum/evil/bin') WHERE id = 1`,
			[]string{`PATH holds "/home/magnum/evil/bin", a folder no PATH of this machine's magnum holds`}},
		{"env path", `UPDATE sessions SET env_json = json_set(env_json, '$.MAGNUM_HOOK_BIN', '/home/magnum/evil') WHERE id = 1`,
			[]string{"sessions.env_json:MAGNUM_HOOK_BIN of row 1 is /home/magnum/evil, under none", "MAGNUM_HOOK_BIN can run code"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, _, reverse := serverCopy(t)
			if _, err := h.st.DB().ExecContext(context.Background(), c.plant); err != nil {
				t.Fatal(err)
			}
			for _, args := range [][]string{append([]string{reverse[0], "--verify"}, reverse[2:]...), reverse} {
				if code := h.run(args...); code != 1 {
					t.Fatalf("%v: exit %d: %s%s", args[1], code, h.out.String(), h.errb.String())
				}
				for _, w := range c.want {
					if !strings.Contains(h.errb.String(), w) {
						t.Errorf("%v: refusals lack %q:\n%s", args[1], w, h.errb.String())
					}
				}
				if !strings.Contains(h.errb.String(), "nothing was written") {
					t.Errorf("%v: %s", args[1], h.errb.String())
				}
			}
			if sl, _ := h.st.SlotByID(context.Background(), h.slot.ID); sl.Path != rhServerWork+"/talkable.review1" {
				t.Errorf("a refused reverse restored the slot: %s", sl.Path)
			}
		})
	}
}

// Without the map of the server's slot folder, the server's paths are
// under none of this machine's roots: the copy is refused, by row.
func TestRegistryRehomeVerifyNeedsAMapOfTheServersFolders(t *testing.T) {
	h, _, reverse := serverCopy(t)
	var args []string
	for i := 0; i < len(reverse); i++ {
		if reverse[i] == "--map" && strings.HasPrefix(reverse[i+1], rhServerWork+"=") {
			i++
			continue
		}
		args = append(args, reverse[i])
	}
	if code := h.run(args...); code != 1 || !strings.Contains(h.errb.String(), "sessions.cwd of row 2 is "+rhServerWork+"/talkable.review1") {
		t.Fatalf("exit %d: %s", code, h.errb.String())
	}
}
