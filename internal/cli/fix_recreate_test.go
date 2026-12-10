package cli

import (
	"testing"

	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/store"
)

// `magnum fix --recreate-dbs` on a PR the factory fixes sends the factory
// its fix with RecreateDBs, which its claim takes (the factory refuses it
// unless failed starts of the reset class wait on you), and prints the
// answer; on a PR magnum fixes it is refused with nothing sent to either
// daemon, since only the factory's fix copies have databases its claim
// recreates; beside --off, --on, --done, --ci, --decide or --drop-push it
// is a usage error.
func TestFixRecreateDBsGoesAloneAndToTheFactoryOnly(t *testing.T) {
	fh := newFactoryHarness(t)
	fh.ownPR(store.PRReviewed)
	fh.seedPR(trialRepo, 6, store.PRReviewed) // magnum fixes it
	fh.answerAll(registry.RequestDone, "queued a fix of zhuravel/trial#5 at abc1234; its claim first recreates the databases of the fix copy it takes")

	for _, extra := range [][]string{{"--off"}, {"--on"}, {"--done"}, {"--ci"}, {"--decide", "4322458360=go"}, {"--drop-push"}} {
		fh.errb.Reset()
		args := append([]string{shopRef, "--recreate-dbs", "--yes"}, extra...)
		if code := fh.cmd("fix", args...); code != 2 {
			t.Errorf("%v: exit %d, want 2: %s", args, code, fh.errb.String())
		}
		actContains(t, fh.errb.String(), "--recreate-dbs goes alone")
	}

	fh.errb.Reset()
	if code := fh.cmd("fix", trialRepo+"#6", "--recreate-dbs", "--yes"); code != 1 {
		t.Fatalf("on magnum's PR: exit %d, want 1: %s", code, fh.errb.String())
	}
	actContains(t, fh.errb.String(), "--recreate-dbs is the factory's, for a PR it fixes, and magnum fixes this one")
	if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 0 {
		t.Fatalf("the factory's %v and magnum's %+v after a refusal, want nothing sent", freqKinds(freqs), mreqs)
	}

	// Without a terminal to ask on (an agent's shell, a script) it needs
	// --yes, as --ci does: it never recreates databases on nobody's word
	// (the reviewer's P3-5 on 8ef4cf3f).
	fh.d.StdinTTY, fh.d.StdoutTTY = false, false
	fh.errb.Reset()
	if code := fh.cmd("fix", shopRef, "--recreate-dbs"); code != 2 {
		t.Fatalf("no terminal, no --yes: exit %d, want 2: %s", code, fh.errb.String())
	}
	actContains(t, fh.errb.String(), "a recreate of the fix copy's databases asks y/N on a terminal, and there is none: pass --yes")
	if freqs, mreqs := fh.freqs(), fh.requests(); len(freqs) != 0 || len(mreqs) != 0 {
		t.Fatalf("the factory's %v and magnum's %+v without --yes, want nothing sent", freqKinds(freqs), mreqs)
	}

	fh.errb.Reset()
	if code := fh.cmd("fix", shopRef, "--recreate-dbs", "--yes"); code != 0 {
		t.Fatalf("exit %d: %s", code, fh.errb.String())
	}
	freqs := fh.freqs()
	if len(freqs) != 1 || freqs[0].Kind != factory.ReqFix || len(fh.requests()) != 0 {
		t.Fatalf("the factory's %v and magnum's %+v, want the factory's fix alone", freqKinds(freqs), fh.requests())
	}
	if p := actDecode[factory.FixPayload](t, freqs[0].Payload); !p.RecreateDBs || p.DryRun || p.Number != 5 {
		t.Fatalf("the payload %+v, want a fix of #5 that recreates the databases", p)
	}
	actContains(t, fh.out.String(), "its claim first recreates the databases of the fix copy it takes")
}
