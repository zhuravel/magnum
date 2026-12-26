package cli

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/engine"
	"github.com/zhuravel/magnum/internal/needyou"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/tui"
)

// pauseCauses are the reasons of an agent kind's pause only you can end, as
// needyou names them: its login, its hooks' review. A pause by a usage
// limit, an overload or the budget's cap ends by itself.
var pauseCauses = map[string]string{
	string(agents.HealthLoginRequired): needyou.CauseLogin,
	engine.HooksReviewPauseReason:      needyou.CauseHooks,
}

// yourPauses are the review daemon's pauses only you can end, as st keeps
// them: of each agent kind cfg's roles launch (pauseCauses), and of each
// watch paused since a review went out under the wrong login, each pool's
// setup failure that several of its slots share (engine.SharedSetup), and the phone
// channel while its messages fail (store.KVPhoneFailed). Each stands
// since its reason was written (the daemon renews its end alone). The pause
// you set (`magnum pause`) is your choice, and the holds that end by
// themselves (a usage limit, an overload, the budget, the infrastructure's,
// memory) wait on nobody.
func yourPauses(ctx context.Context, st *store.Store, cfg *config.Config, now time.Time) ([]needyou.Item, error) {
	reasons, err := st.KVSince(ctx, store.KVToolPausedReason("*"))
	if err != nil {
		return nil, err
	}
	var out []needyou.Item
	for _, kind := range rolesAllKinds(cfg) {
		r, ok := reasons[store.KVToolPausedReason(kind)]
		if cause := pauseCauses[r.Value]; ok && cause != "" {
			out = append(out, needyou.Pause(kind, cause, r.At, now))
		}
	}
	watches, err := st.KVSince(ctx, store.KVWatchPaused("*"))
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for _, w := range cfg.Watches {
		k := store.KVWatchPaused(w.Owner)
		if r := watches[k]; r.Value != "" && !seen[k] {
			seen[k] = true
			out = append(out, needyou.PauseWatch(strings.ToLower(w.Owner), r.At, now))
		}
	}
	raw, _, err := st.GetKV(ctx, engine.KVSharedSetup)
	if err != nil {
		return nil, err
	}
	for _, r := range engine.ParseSharedSetups(raw) {
		if r.Open() && cfg.PoolFor(r.Pool) != nil {
			it := needyou.SharedSetup(r.Pool, r.ID(), r.Size(), r.Causes(), r.Since, now)
			it.Line = strings.Join(append([]string{it.Line}, r.Operator.Lines()...), "; ") // its Words stay: they are said aloud
			out = append(out, it)
		}
	}
	if cfg.Herdr.UrgentPush != "" {
		if v, _, err := st.GetKV(ctx, store.KVPhoneFailed); err != nil {
			return nil, err
		} else if f, ok := store.ParsePhoneFailure(v); ok {
			out = append(out, needyou.PhonePause(f.Result, f.Since, now))
		}
	}
	return out, nil
}

// reviewWaits is the review daemon's part of what waits on you: its rows
// and its pauses; ok says both were read.
type reviewWaits struct {
	rows   []tui.PRBoardRow
	pauses []needyou.Item
	ok     bool
}

// waits is the rows and the pauses at now.
func (r *reviewNeedsRows) waits(ctx context.Context, now time.Time) reviewWaits {
	rows, ok := r.read(ctx, now)
	return r.waitsWith(ctx, now, rows, ok)
}

// waitsWith is rows (ok: they were read) with the pauses at now, read at
// most once per needsRefresh from the registry the rows' own read uses.
func (r *reviewNeedsRows) waitsWith(ctx context.Context, now time.Time, rows []tui.PRBoardRow, ok bool) reviewWaits {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !fresh(r.pausesAt, now) {
		r.pausesAt, r.pauses, r.pausesOK = now, nil, false
		if r.open() {
			var err error
			r.pauses, err = yourPauses(ctx, r.st, r.c.Config, now)
			r.pausesOK = err == nil
		}
	}
	return reviewWaits{rows: rows, pauses: slices.Clone(r.pauses), ok: ok && r.pausesOK}
}
