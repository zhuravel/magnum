package engine

// Another clauth account from a click in Slack (clicks.go; DECISIONS "a
// paused agent CLI goes on with another account from a click in Slack"): an
// agent kind is paused since its account hit a usage limit, and the button
// names the account to go on with. `clauth switch` runs on the heavy worker,
// so one at a time, after a claim that names the click, the pause and both
// accounts. Only the claim lets a later try or a later daemon finish it, and
// only clauth's status, never its exit code, says that it worked. Then the
// daemon does at once what it does when it sees another login
// (codex_login.go, claude_login.go), with the time of the switch.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/clauth"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/usage"
)

// ReqSwitchAccount switches the clauth account of a paused agent kind
// (AccountPayload). Only a click in Slack sends it: `clauth switch` is the
// command.
const ReqSwitchAccount = "switch_account"

const (
	// kvAccountSwitch holds the last claim (AccountSwitch, JSON).
	kvAccountSwitch = "account_switch.claim"
	// kvClaudeSwitched marks a switch of the Claude account that magnum made
	// and whose new login .claude.json does not name yet: clauth empties it
	// until a Claude Code process starts.
	kvClaudeSwitched = "claude.login_switched"
	// switchLookFor is how long the daemon looks for the outcome of a claim.
	switchLookFor = time.Hour
	// switchBegan starts the result of a claim that ended without a switch:
	// "nothing was done" would claim too much.
	switchBegan = "The switch began, but "
)

var (
	// errLookAgain leaves a request on the heavy worker pending for the next tick.
	errLookAgain = errors.New("not over yet")
	// errNoActive is a status that did not read: clauth lists no account when it cannot read its own list.
	errNoActive = errors.New("clauth names no active account")
)

// AccountExpect is what a button for another account is made for: the pause
// of Kind that began at Since, while From is active (clauth.Choice.Active).
type AccountExpect struct {
	Kind  string    `json:"kind"`
	Since time.Time `json:"since"`
	From  string    `json:"from"`
	To    string    `json:"to"`
}

// AccountPayload is the payload of ReqSwitchAccount.
type AccountPayload struct {
	Click
	Expect *AccountExpect `json:"expect,omitempty"`
}

// AccountSwitch is the claim of a click that the daemon took: written before
// clauth runs, and with its Result once it is over.
type AccountSwitch struct {
	AccountExpect
	Receipt string    `json:"receipt"`
	At      time.Time `json:"at"`
	Login   string    `json:"login,omitempty"` // the CLI's login before (usage.Login), "" when it named none
	Began   time.Time `json:"began,omitzero"`  // right before clauth ran: the time of the switch for all that compares one
	Ran     time.Time `json:"ran,omitzero"`    // when clauth's switch returned: it never runs again for this claim
	Result  string    `json:"result,omitempty"`
	Failed  bool      `json:"failed,omitempty"`
}

// Runs says that the daemon still works on the claim or looks how it ended.
func (c AccountSwitch) Runs(now time.Time) bool {
	return c.Receipt != "" && c.Result == "" && now.Sub(c.At) <= switchLookFor
}

// SwitchBegan says that result is of a click whose switch began.
func SwitchBegan(result string) bool { return strings.HasPrefix(result, switchBegan) }

// LastAccountSwitch is the last claim in st, a zero one when there is none.
func LastAccountSwitch(ctx context.Context, st *store.Store) (AccountSwitch, error) {
	var c AccountSwitch
	raw, ok, err := st.GetKV(ctx, kvAccountSwitch)
	if err != nil || !ok {
		return c, err
	}
	if err := json.Unmarshal([]byte(raw), &c); err != nil {
		return AccountSwitch{}, fmt.Errorf("the last switch of an account: %w", err)
	}
	return c, nil
}

// AccountPause is the pause of an agent kind at a usage limit that another
// account may help: Since, when it began, names it.
type AccountPause struct {
	Kind         string
	Since, Until time.Time
}

// AccountPauses are the usage-limit pauses in force of the agent kinds
// whose CLI clauth switches (its harnesses have the kinds' names). A pause
// of magnum's own cap ([usage]) is none: another account ends it only after
// a new reading; one of a kind whose login clauth does not switch is none
// (ownLogin).
func AccountPauses(ctx context.Context, st *store.Store, cfg *config.Config, now time.Time) ([]AccountPause, error) {
	var out []AccountPause
	for _, kind := range slices.Concat(ClaudeKinds(cfg), BudgetKinds(cfg)) {
		key := store.KVToolPausedReason(kind)
		reason, err := st.KVSince(ctx, key)
		if err != nil {
			return nil, err
		}
		if reason[key].Value != string(agents.HealthUsageLimit) || ownLogin(cfg, kind) {
			continue
		}
		raw, _, err := st.GetKV(ctx, store.KVToolPausedUntil(kind))
		if err != nil {
			return nil, err
		}
		if until, err := store.ParseTime(raw); err == nil && until.After(now) {
			out = append(out, AccountPause{Kind: kind, Since: reason[key].At, Until: until})
		}
	}
	return out, nil
}

// ownLogin reports whether a role of kind, the review's or the factory's, may
// run with a config directory of its own, from its env or that of a pool or a
// repository: its login is then not the one that clauth switches. For Codex
// the home that magnum and clauth take is none.
func ownLogin(cfg *config.Config, kind string) bool {
	own := func(env map[string]string) bool {
		if kind == agents.KindClaude {
			return env["CLAUDE_CONFIG_DIR"] != ""
		}
		home := env["CODEX_HOME"]
		return home != "" && filepath.Clean(paths.Expand(home)) != filepath.Clean(usage.DefaultCodexHome())
	}
	return slices.ContainsFunc(slices.Concat(cfg.AllRoles(), cfg.Factory.Roles), func(r config.Role) bool { return r.AgentKind() == kind && own(cfg.RoleEnv(r)) }) ||
		slices.ContainsFunc(cfg.Pools, func(p config.Pool) bool { return own(p.Env) }) ||
		slices.ContainsFunc(cfg.Repos, func(r config.Repo) bool { return own(r.Env) }) ||
		slices.ContainsFunc(cfg.Factory.Repos, func(r config.FactoryRepo) bool { return own(r.Env) })
}

// requestSwitchAccount answers a click for another account, on the heavy
// worker.
func (e *Engine) requestSwitchAccount(ctx context.Context, req store.Request) {
	p, ok := payload[AccountPayload](e, ctx, req)
	if !ok {
		return
	}
	err := checkClick(p.Click, p.Expect != nil)
	if err == nil && p.Surface == "" {
		err = errors.New("only a click in Slack asks for this: use `clauth switch`")
	}
	if err != nil {
		e.complete(ctx, req.ID, err, "")
		return
	}
	e.heavyRequest(req.ID, func(ctx context.Context) (string, error) { return e.switchAccount(ctx, p, req.CreatedAt) })
}

func (e *Engine) switchAccount(ctx context.Context, p AccountPayload, created time.Time) (string, error) {
	c, err := e.claimSwitch(ctx, p, created)
	if err != nil {
		return "", err
	}
	if c.Result != "" { // a daemon that stopped before it answered the request
		return c.answer()
	}
	for ran := false; ; ran = true {
		st, err := e.d.Clauth.Status(ctx)
		choice := st.Choice(c.Kind, e.now())
		switch {
		case err != nil:
			return e.switchUnknown(ctx, c, err)
		case choice.Active == "":
			return e.switchUnknown(ctx, c, errNoActive)
		case choice.Active == c.To:
			return e.accountSwitched(ctx, c)
		case ran && choice.Active == c.From:
			return e.endSwitch(ctx, c, "clauth needs you: run `clauth switch` in a terminal")
		case choice.Active != c.From || !c.Ran.IsZero():
			return e.endSwitch(ctx, c, "the active account is "+clauth.Words(choice.Active)+" now")
		}
		switch stands, err := e.accountPaused(ctx, c.AccountExpect); {
		case !c.Runs(e.now()):
			return e.endSwitch(ctx, c, "it was not made in time: the account is the same")
		case err != nil:
			return e.switchUnknown(ctx, c, err)
		case !stands:
			return e.endSwitch(ctx, c, "the pause was over first: the account is the same")
		case !choice.Has(c.To):
			return e.endSwitch(ctx, c, "Magnum cannot tell that the other account has room now: the account is the same")
		}
		c.Began = e.now()
		if err := e.storeSwitch(ctx, c); err != nil {
			return e.switchUnknown(ctx, c, err)
		}
		if err := e.d.Clauth.Switch(ctx, c.To); err != nil {
			e.warnUnlessStopped(ctx, err, "switch the account; clauth's status says what became of it", "tool", c.Kind)
		}
		if ctx.Err() != nil {
			return "", ctx.Err() // the request stays pending, and the claim lets the next daemon finish
		}
		c.Ran = e.now()
		e.keepSwitch(ctx, c)
	}
}

// claimSwitch is the claim of the click of p: the one it has already, else a
// new one when the button of p would be made now. Without a claim nothing
// was done, and the error says why not.
func (e *Engine) claimSwitch(ctx context.Context, p AccountPayload, created time.Time) (AccountSwitch, error) {
	unread := func(err error) (AccountSwitch, error) {
		e.warnUnlessStopped(ctx, err, "a click for another account: nothing was done", "receipt", p.Receipt)
		return AccountSwitch{}, errors.New("the accounts could not be read: the log of Magnum says why")
	}
	refuse := func(why string) (AccountSwitch, error) { return AccountSwitch{}, errors.New(why) }
	x, now := *p.Expect, e.now()
	last, err := LastAccountSwitch(ctx, e.st)
	switch {
	case err != nil:
		return unread(err)
	case last.Receipt == p.Receipt:
		return last, nil
	}
	if err := e.mayClick(ctx, p.Click); err != nil {
		return AccountSwitch{}, err
	}
	switch {
	case now.Sub(created) > clickTTL:
		return refuse("the click waited longer than " + humanDuration(clickTTL) + " for Magnum")
	case last.Runs(now):
		return refuse("another switch of an account is not over yet: try again later")
	case e.d.Clauth == nil || e.d.DryRun:
		return refuse("this Magnum does not switch accounts")
	case ownLogin(e.cfg, x.Kind):
		return refuse("a role of " + x.Kind + " has a login of its own, which clauth does not switch")
	}
	if stands, err := e.accountPaused(ctx, x); err != nil {
		return unread(err)
	} else if !stands {
		return refuse("that pause is over")
	}
	st, err := e.d.Clauth.Status(ctx)
	if err != nil {
		return unread(err)
	}
	choice := st.Choice(x.Kind, now)
	switch {
	case choice.Active == "":
		return unread(errNoActive)
	case choice.Active != x.From:
		return refuse("the active account is " + clauth.Words(choice.Active) + " now")
	case !choice.Has(x.To):
		return refuse("Magnum cannot tell that the account has room now")
	}
	c := AccountSwitch{AccountExpect: x, Receipt: p.Receipt, At: now}
	if c.Login, err = e.loginNow(x.Kind); err != nil && x.Kind != agents.KindClaude { // Claude's names none after a switch
		return unread(err)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return unread(err)
	}
	took, err := e.whilePaused(ctx, x, map[string]string{kvAccountSwitch: string(raw)})
	switch {
	case err != nil:
		return unread(err)
	case !took:
		return refuse("that pause is over")
	}
	return c, nil
}

// loginNow is the login that the CLI of kind reads now (usage.Login).
func (e *Engine) loginNow(kind string) (string, error) {
	switch {
	case kind == agents.KindClaude && e.d.ClaudeLogin != nil:
		l, err := e.d.ClaudeLogin()
		return l.Fingerprint, err
	case kind == agents.KindCodex && e.d.CodexLogin != nil:
		l, err := e.d.CodexLogin(e.cfg.Usage.CodexHome)
		return l.Fingerprint, err
	}
	return "", errors.New("Magnum does not read the login of " + kind)
}

// accountPaused reports whether the pause of x is in force.
func (e *Engine) accountPaused(ctx context.Context, x AccountExpect) (bool, error) {
	pauses, err := AccountPauses(ctx, e.st, e.cfg, e.now())
	return slices.ContainsFunc(pauses, func(p AccountPause) bool { return p.Kind == x.Kind && p.Since.Equal(x.Since) }), err
}

// whilePaused writes set and drops del in one transaction, only while the
// pause of x stands.
func (e *Engine) whilePaused(ctx context.Context, x AccountExpect, set map[string]string, del ...string) (bool, error) {
	return e.st.ChangeKVWhile(ctx, store.KVToolPausedReason(x.Kind), store.KVEntry{Value: string(agents.HealthUsageLimit), At: x.Since}, set, del...)
}

// accountSwitched finishes claim c, whose account clauth calls active: the
// sessions started before the switch restart after their turn, the budget
// reading from before it is overruled, and c's pause alone is lifted. It may
// run again after a restart.
func (e *Engine) accountSwitched(ctx context.Context, c AccountSwitch) (string, error) {
	login, err := e.loginNow(c.Kind)
	at := c.Began
	if at.IsZero() { // another one switched to it after the claim
		at = c.At
	}
	stamp := store.FormatTime(at)
	why := restartClaudeLoginChanged
	switch {
	case c.Kind == agents.KindClaude:
		e.setKV(ctx, KVClaudeLoginAt, stamp)
		if err == nil && login != c.Login {
			e.setKV(ctx, KVClaudeLogin, login)
		} else {
			e.setKV(ctx, kvClaudeSwitched, stamp) // checkClaudeLogin keeps the new login once it is there
		}
	case err != nil:
		return e.switchUnknown(ctx, c, err)
	case login == c.Login:
		return e.endSwitch(ctx, c, "Codex still reads the login from before: look at `clauth status`")
	default:
		why = restartLoginChanged
		e.setKV(ctx, KVCodexLoginAt, stamp)
		e.setKV(ctx, KVCodexLogin, login)
		e.overruleBudgetAt(ctx, at)
	}
	e.setKV(ctx, store.KVToolSwitchedAt(c.Kind), stamp) // the factory's word to lift its own pause
	e.setKV(ctx, store.KVToolPauseLiftedAt(c.Kind), stamp)
	n := len(e.markRestart(ctx, e.sessionsBefore(ctx, []string{c.Kind}, at, "account switch"), why))

	name := strings.ToUpper(c.Kind[:1]) + c.Kind[1:]
	over := c
	over.Result = fmt.Sprintf("%s uses the account %s now, and its pause is lifted.", name, clauth.Words(c.To))
	raw, err := json.Marshal(over)
	if err != nil {
		return "", err
	}
	lifted, err := e.whilePaused(ctx, c.AccountExpect, map[string]string{kvAccountSwitch: string(raw)}, toolPauseKeys(c.Kind)...)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "lift the pause after a switch of the account", "tool", c.Kind)
		return "", errLookAgain
	}
	if lifted {
		e.toolPauseEnded(ctx, c.Kind, string(agents.HealthUsageLimit))
		e.event(ctx, "info", "tool:"+c.Kind, "tool.resumed", fmt.Sprintf("%s pause (%s) lifted: a click in Slack switched its account", c.Kind, agents.HealthUsageLimit), nil)
	} else {
		over.Result = fmt.Sprintf("%s uses the account %s now. The pause that you saw was over already.", name, clauth.Words(c.To))
		e.keepSwitch(ctx, over)
	}
	e.event(ctx, "info", "tool:"+c.Kind, "tool.account_switched", fmt.Sprintf("a click in Slack switched the account of %s from %s to %s", c.Kind, clauth.Words(c.From), clauth.Words(c.To)),
		map[string]any{"sessions": n, "lifted": lifted, "since": stamp})
	return over.answer()
}

// switchUnknown is a claim whose outcome could not be read (err): the daemon
// looks again at the next tick, and gives up after switchLookFor.
func (e *Engine) switchUnknown(ctx context.Context, c AccountSwitch, err error) (string, error) {
	if said := c.Receipt + err.Error(); e.switchTrouble != said { // not changed: that is the tick's
		e.switchTrouble = said
		e.warnUnlessStopped(ctx, err, "whether the account was switched is not known yet", "tool", c.Kind)
	}
	if ctx.Err() == nil && !c.Runs(e.now()) {
		return e.endSwitch(ctx, c, "Magnum does not know whether it worked: look at `clauth status`")
	}
	return "", errLookAgain
}

// endSwitch ends claim c without a switch by magnum, for why.
func (e *Engine) endSwitch(ctx context.Context, c AccountSwitch, why string) (string, error) {
	c.Result, c.Failed = switchBegan+why+".", true
	e.keepSwitch(ctx, c)
	return c.answer()
}

func (c AccountSwitch) answer() (string, error) {
	if c.Failed {
		return "", errors.New(c.Result)
	}
	return c.Result, nil
}

func (e *Engine) keepSwitch(ctx context.Context, c AccountSwitch) {
	if err := e.storeSwitch(ctx, c); err != nil {
		e.warnUnlessStopped(ctx, err, "keep the switch of an account")
	}
}

func (e *Engine) storeSwitch(ctx context.Context, c AccountSwitch) error {
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return e.st.SetKV(ctx, kvAccountSwitch, string(raw))
}

// switching reports whether a click's switch of kind's account runs: the
// minute checks of the logins leave the login to it meanwhile.
func (e *Engine) switching(ctx context.Context, kind string) bool {
	c, err := LastAccountSwitch(ctx, e.st)
	if err != nil {
		e.warnUnlessStopped(ctx, err, "whether an account is switched now")
	}
	return c.Kind == kind && c.Runs(e.now())
}
