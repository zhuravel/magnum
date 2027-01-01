package engine

// Infrastructure failures: a fetch, clone, checkout or dependency step that
// failed for a reason no PR caused (an SSH key the agent lost, DNS, the
// network, TLS, a toolchain step failing the same way for several PRs). One
// such failure pauses dispatch for everything, toasts once and is never
// charged to the PR; a probe (`git ls-remote` of a watched clone's origin)
// lifts the pause once the outside world answers again.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/alertspool"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Infrastructure pause timing.
const (
	infraBackoffFirst = 2 * time.Minute  // the first pause, and the first probe
	infraBackoffMax   = 30 * time.Minute // a failing probe doubles the wait up to this
	// infraBackoffKeep is how long a backoff counts after its wait ended: a
	// failure within it pauses twice as long, a later one starts at
	// infraBackoffFirst again.
	infraBackoffKeep = 30 * time.Minute
	// depsWindow: the same dependency-step error on two different PRs within
	// this window is an infrastructure failure, not the PRs'.
	depsWindow       = 10 * time.Minute
	infraToastWindow = 24 * time.Hour
	infraProbeTime   = 30 * time.Second
	infraDetailRunes = 300
)

// infraCause names the infrastructure failure err reports ("" = none of the
// known patterns: SSH key refused, then the network's: DNS, timeouts and
// refusals, TLS, a server curl could not reach, github.NetworkCause).
func infraCause(err error) string {
	if err == nil {
		return ""
	}
	msg := err.Error()
	if strings.Contains(strings.ToLower(msg), "permission denied (publickey") {
		return "SSH key refused"
	}
	return github.NetworkCause(msg)
}

// depsFailure is the last dependency-step failure of a checkout.
type depsFailure struct {
	sig  string
	prID int64
	at   time.Time
}

// depsStepMarker is how a failed pool deps step reads (slots' runLogged label
// "deps <slot>: <script>").
const depsStepMarker = "slots: deps "

// durationRe finds how long something took.
var durationRe = regexp.MustCompile(`\b\d+(?:\.\d+)? ?(?:ms|s|seconds?|minutes?)\b`)

// depsSignature is a dependency-step failure with the slot's own name and
// path taken out (exit status and, when the command ran, its output from the
// line that names the cause on, without how long anything took), so the same
// failure in two slots compares equal; "" when err is not one.
func depsSignature(err error, slotName, slotPath string) string {
	if err == nil || !strings.Contains(err.Error(), depsStepMarker) {
		return ""
	}
	sig := err.Error()
	if i := strings.Index(sig, depsStepMarker); i >= 0 {
		sig = sig[i:]
	}
	if xe, ok := errors.AsType[*execx.ExitError](err); ok {
		out := strings.TrimSpace(execx.Redact(xe.Stderr))
		cause := attention.OutputCause(out)
		_, rest, _ := strings.Cut(out, cause)
		sig = fmt.Sprintf("exit %d: %s%s", xe.Code, cause, durationRe.ReplaceAllString(rest, "#"))
	}
	for _, s := range []string{slotPath, slotName} {
		if s != "" {
			sig = strings.ReplaceAll(sig, s, "<slot>")
		}
	}
	return sig
}

// checkoutInfra reports the infrastructure cause of a failed checkout of
// prID ("" = the PR's own failure): a known pattern, or a dependency step
// failing exactly as it did for another PR within depsWindow.
func (e *Engine) checkoutInfra(err error, prID int64, slotName, slotPath string) string {
	if cause := infraCause(err); cause != "" {
		return cause
	}
	sig := depsSignature(err, slotName, slotPath)
	if sig == "" {
		return ""
	}
	now := e.now()
	e.infraMu.Lock()
	defer e.infraMu.Unlock()
	prev := e.depsFail
	e.depsFail = depsFailure{sig: sig, prID: prID, at: now}
	if prev.sig == sig && prev.prID != prID && now.Sub(prev.at) <= depsWindow {
		return "dependency step fails for every PR"
	}
	return ""
}

// infraPauseRec is the infrastructure pause as kv holds it.
type infraPauseRec struct {
	Until  time.Time // the next probe
	Reason string
	Detail string
}

func (e *Engine) infraPause(ctx context.Context) (infraPauseRec, bool) {
	until, ok := e.kvTime(ctx, KVInfraPausedUntil)
	if !ok {
		return infraPauseRec{}, false
	}
	reason, _ := e.getKV(ctx, KVInfraPausedReason)
	detail, _ := e.getKV(ctx, KVInfraPausedDetail)
	return infraPauseRec{Until: until, Reason: reason, Detail: detail}, true
}

// growInfraBackoff doubles the recorded wait (KVInfraBackoff:
// infraBackoffFirst with none, infraBackoffMax at most), records it with
// the time and returns it. The record is "<wait> <when it began>". A pause
// that begins (fresh) counts a recorded wait only within infraBackoffKeep
// of its end: an older one, and one an older build recorded without its
// time, start at infraBackoffFirst again (a 16-minute backoff a resume by
// hand left made one failed fetch a day later a 30-minute pause). A probe
// that failed is of the pause in force, whose wait just ended, so it always
// counts. The caller holds infraMu.
func (e *Engine) growInfraBackoff(ctx context.Context, fresh bool) time.Duration {
	now, d := e.now(), infraBackoffFirst
	if v, ok := e.getKV(ctx, KVInfraBackoff); ok {
		wait, began, _ := strings.Cut(v, " ")
		prev, perr := time.ParseDuration(wait)
		at, terr := store.ParseTime(began)
		if perr == nil && prev > 0 && (!fresh || (terr == nil && !now.After(at.Add(prev).Add(infraBackoffKeep)))) {
			d = min(prev*2, infraBackoffMax)
		}
	}
	e.setKV(ctx, KVInfraBackoff, d.String()+" "+store.FormatTime(now))
	return d
}

// pauseInfra closes dispatch after an infrastructure failure and returns
// when its probe runs. A pause already in force is kept as is: concurrent
// failures pause once and toast once. probeDir is a clone whose origin the
// probe asks (""= any watched clone). Its wait is twice the last one's
// while that one ended within infraBackoffKeep, else infraBackoffFirst
// (growInfraBackoff).
func (e *Engine) pauseInfra(ctx context.Context, cause string, err error, probeDir string) time.Time {
	e.infraMu.Lock()
	defer e.infraMu.Unlock()
	if p, ok := e.infraPause(ctx); ok {
		return p.Until
	}
	d := e.growInfraBackoff(ctx, true)
	until := e.now().Add(d)
	detail := clipRunes(execx.Redact(err.Error()), infraDetailRunes)
	e.setKV(ctx, KVInfraPausedUntil, store.FormatTime(until))
	e.setKV(ctx, KVInfraPausedReason, cause)
	e.setKV(ctx, KVInfraPausedDetail, detail)
	if probeDir != "" {
		e.setKV(ctx, kvInfraProbeDir, probeDir)
	}
	e.event(ctx, "warn", "", "infra.paused", fmt.Sprintf("dispatch paused (%s); probing from %s: %s", cause, until.Local().Format("15:04"), detail), nil)
	e.urgent("infra", "Magnum: reviews paused ("+cause+")",
		detail+"\nNo PR is charged; Magnum probes `git ls-remote` and resumes by itself (magnum status).", infraToastWindow)
	e.spool(alertspool.Record{Kind: alertspool.InfraPaused, Until: until}) // alerts.go
	return until
}

// probeInfra runs the infrastructure probe once the pause's wait is over:
// success lifts the pause (and its toast's dedup record), failure waits
// twice as long (up to infraBackoffMax). Without a probe or a clone to
// probe the pause lifts when its wait ends, keeping the backoff, so a
// failure right after (within infraBackoffKeep) pauses longer.
func (e *Engine) probeInfra(ctx context.Context) {
	p, ok := e.infraPause(ctx)
	if !ok || e.now().Before(p.Until) {
		return
	}
	if e.d.DryRun {
		e.rec.Record(ctx, "infra", "probe", "infrastructure pause ("+p.Reason+") would be probed")
		return
	}
	dir := e.infraProbeDir(ctx)
	if e.d.Probe == nil || dir == "" {
		e.clearInfraPause(ctx, false)
		e.event(ctx, "info", "", "infra.resumed", "infrastructure pause ("+p.Reason+") ended (nothing to probe)", nil)
		return
	}
	pctx, cancel := context.WithTimeout(ctx, infraProbeTime)
	err := e.d.Probe(pctx, dir)
	cancel()
	if err != nil {
		e.infraMu.Lock()
		d := e.growInfraBackoff(ctx, false)
		e.setKV(ctx, KVInfraPausedUntil, store.FormatTime(e.now().Add(d)))
		if cause := infraCause(err); cause != "" {
			e.setKV(ctx, KVInfraPausedReason, cause)
		}
		e.setKV(ctx, KVInfraPausedDetail, clipRunes(execx.Redact(err.Error()), infraDetailRunes))
		e.infraMu.Unlock()
		e.log.Info("infrastructure probe failed; dispatch stays paused", "dir", dir, "next", d, "err", err)
		return
	}
	e.clearInfraPause(ctx, true)
	e.event(ctx, "info", "", "infra.resumed", "infrastructure pause ("+p.Reason+") ended: "+dir+" reaches its origin again", nil)
}

// clearInfraPause lifts the infrastructure pause; recovered (a probe
// succeeded, or `magnum resume` said the outside world answers again) also
// resets the backoff, so the next failure pauses for infraBackoffFirst.
func (e *Engine) clearInfraPause(ctx context.Context, recovered bool) {
	e.infraMu.Lock()
	defer e.infraMu.Unlock()
	e.forgetSend(ctx, "infra")
	e.delKV(ctx, KVInfraPausedUntil, KVInfraPausedReason, KVInfraPausedDetail, kvInfraProbeDir)
	if recovered {
		e.delKV(ctx, KVInfraBackoff)
	}
}

// infraProbeDir is the clone the probe asks: the one whose failure paused
// dispatch, else a pool's main clone, else any watched repository's clone
// ("" = none exists).
func (e *Engine) infraProbeDir(ctx context.Context) string {
	var dirs []string
	if v, ok := e.getKV(ctx, kvInfraProbeDir); ok {
		dirs = append(dirs, v)
	}
	for _, p := range e.cfg.Pools {
		dirs = append(dirs, p.MainClone)
	}
	if repos, err := e.st.ListRepos(ctx); err == nil {
		for _, r := range repos {
			dirs = append(dirs, deref(r.ClonePath))
		}
	}
	for _, d := range dirs {
		if d == "" {
			continue
		}
		if _, err := os.Stat(d); err == nil {
			return d
		}
	}
	return ""
}

// gitProbe is the real Deps.Probe: `git ls-remote <origin> HEAD` in dir,
// reaching origin the way the daemon's fetches do (gitx NetworkRemote: a
// github.com SSH origin over HTTPS through gh), so a locked ssh-agent cannot
// keep an infrastructure pause alive after the network is back.
func gitProbe(g *gitx.Client) func(ctx context.Context, dir string) error {
	return func(ctx context.Context, dir string) error {
		_, err := g.LsRemote(ctx, dir, infraProbeTime, "HEAD")
		return err
	}
}

// clipRunes shortens s to at most n runes with a trailing ellipsis.
func clipRunes(s string, n int) string {
	return textx.Clip(strings.TrimSpace(s), n)
}

// InfraCause names the infrastructure failure err reports, "" for none of
// the known patterns (an SSH key refused, then the network's: DNS, timeouts
// and refusals, TLS, a server curl could not reach): what pauses the review
// daemon's dispatch, for the factory's infrastructure hold.
func InfraCause(err error) string { return infraCause(err) }
