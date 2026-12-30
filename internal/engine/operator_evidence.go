package engine

// What the operator agent reads (operator_agent.go): files the daemon
// writes into the run's folder before the agent starts. Everything in them
// goes through one cleaning: no rendered command (its arguments hold the
// pool's env values), no secret, no env value of the pool.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/fsx"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

const (
	operatorEvidenceBack = 24 * time.Hour // how long before the failure the events begin
	operatorEventsMax    = 200            // events of one subject
	operatorOutputMax    = 64 << 10
	operatorFileMax      = 512 << 10 // of a copied file
	operatorFilesMax     = 20        // copied files of a slot
	operatorFilesAll     = 8 << 20   // of all copied files
	// operatorValueMin is the shortest env value of the pool that is taken
	// out of a text whatever its name is: "test" is no secret and is everywhere.
	operatorValueMin = 6
)

// operatorToldKinds are the events whose message holds a cause line at the
// most, never a raw error: only theirs are given to the agent, the others
// by kind alone.
var operatorToldKinds = []string{
	eventSetupStepFailed, eventSharedSetup, eventSharedSetupJoin, eventSharedSetupTry, eventSharedSetupEnded, eventRoundSetupShared,
	eventAttemptsRefunded, eventOperatorStarted, eventOperatorStep, eventOperatorEnded,
	"slot.auto_repaired", "slot.tool_pin", "slot.tool_trial", "pool.tool_adopted", "pool.tool_missing", "pool.tool_trial_failed",
}

// operatorCleaner cleans what the agent reads, and what it says before a
// person, the registry or a prompt gets it.
type operatorCleaner struct {
	values []string // the env values, the longest first
	blind  bool     // some value is not known: every text is left out then
}

// operatorCleanerOf takes out the values of pool's environment as written
// and as each of sls' scripts gets them: with the slot's name, and with its
// database name, and the values that the local mise files of the slots and of
// the main clone set (slots.LocalEnv). A value that is a slot's own name, or the repository's, is
// no secret, and the agent names its steps with it.
func operatorCleanerOf(pool config.Pool, sls []store.Slot) operatorCleaner {
	var c operatorCleaner
	names := []string{pool.Repo}
	for _, sl := range sls {
		names = append(names, sl.Name, slots.SlotDBSlug(sl))
	}
	take := func(name, v string) {
		if v = plainText(v); hides(name, v) && !slices.Contains(names, v) && !slices.Contains(c.values, v) {
			c.values = append(c.values, v)
			if s := scrub.Secrets(v); s != v { // as text leaves it, which scrubs first
				c.values = append(c.values, s)
			}
		}
	}
	envs := []map[string]string{pool.Env}
	for _, n := range names[1:] {
		envs = append(envs, pool.SlotEnv(n))
	}
	for _, env := range envs {
		for k, v := range env {
			take(k, v)
		}
	}
	var dirs []string
	for _, sl := range sls {
		if sl.State != store.SlotRemoved && !slots.IsFreedPath(sl.Path) {
			dirs = append(dirs, sl.Path)
		}
	}
	vals, err := slots.LocalEnv(pool.MainClone, dirs)
	for _, kv := range vals {
		take(kv[0], kv[1])
	}
	c.blind = err != nil
	slices.SortFunc(c.values, func(a, b string) int { return len(b) - len(a) })
	return c
}

// operatorSecretName is a variable whose value is a secret at any length.
var operatorSecretName = regexp.MustCompile(`(?i)password|secret|token|key|credential`)

// hides reports whether the value v of the variable name leaves every text: a
// long one always, a short one of a secret's name unless it is a flag, which
// is everywhere.
func hides(name, v string) bool {
	return len(v) >= operatorValueMin || v != "" && operatorSecretName.MatchString(name) && !slices.Contains([]string{"0", "1", "true", "false"}, v)
}

// OperatorEnvHold says why no run starts on a failure of pool, whose slots
// are sls: the evidence could hold a value that magnum cannot tell from the
// files that set it. "" = it may.
func OperatorEnvHold(pool config.Pool, sls []store.Slot) string {
	if operatorCleanerOf(pool, sls).blind {
		return errOperatorEnv.Error()
	}
	return ""
}

// plainText is s with nothing that acts on a terminal or hides text.
func plainText(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, textx.StripTerminal(s))
}

func (c operatorCleaner) text(s string) string {
	if c.blind {
		return "(left out)"
	}
	s = plainText(s)     // first: a value with a mark in it would not be found
	s = scrub.Secrets(s) // a short value taken out of a label would hide the secret after it
	for _, v := range c.values {
		s = strings.ReplaceAll(s, v, "<env value>")
	}
	return scrub.Secrets(s)
}

// words is s on one line of at most n characters.
func (c operatorCleaner) words(s string, n int) string { return oneLine(c.text(s), n) }

// all is the JSON of v with every text in it cleaned, its keys as they are.
func (c operatorCleaner) all(v any) (any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	var walk func(any) any
	walk = func(v any) any {
		switch v := v.(type) {
		case string:
			return c.text(v)
		case []any:
			for i := range v {
				v[i] = walk(v[i])
			}
		case map[string]any:
			for k := range v {
				v[k] = walk(v[k])
			}
		}
		return v
	}
	return walk(out), nil
}

// operatorCommandRe is a line that shows a command as magnum or a shell's
// trace renders it, with its environment.
var operatorCommandRe = regexp.MustCompile(`\bexec -- |^\+ |\benv [A-Za-z_][A-Za-z0-9_]*=`)

// output is a failed step's stored error text without the rendered command:
// what the command printed.
func (c operatorCleaner) output(s string) string {
	if m := exitedTextRe.FindStringIndex(s); m != nil {
		s = s[m[1]:]
	}
	var out []string
	for line := range strings.Lines(s) {
		if operatorCommandRe.MatchString(line) {
			line = "(a command, left out)\n"
		}
		out = append(out, line)
	}
	s = c.text(strings.Join(out, ""))
	if n := len(s) - operatorOutputMax; n > 0 { // the end tells the error
		s = "(the start is left out)\n" + strings.ToValidUTF8(s[n:], "")
	}
	return s
}

// putEvidence writes v as JSON into the file path.
func putEvidence(path string, v any) error {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false) // people's and commands' text, not a page's
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return err
	}
	return fsx.WriteFileAtomic(path, b.Bytes(), 0o600)
}

// writeOperatorEvidence writes the evidence of the failure r of pool, whose
// slots are sls, into dir, cleaned by c.
func (e *Engine) writeOperatorEvidence(ctx context.Context, dir string, r *SharedSetup, pool config.Pool, sls []store.Slot, c operatorCleaner) error {
	put := func(name string, v any) error {
		v, err := c.all(v)
		if err != nil {
			return err
		}
		return putEvidence(filepath.Join(dir, name), v)
	}
	tools := map[string]slots.ToolReport{}
	if e.d.toolReport != nil {
		tools = e.d.toolReport(ctx, pool, sls)
	}
	return errors.Join(
		put("failure.json", operatorFailure(r, sls)),
		put("events.json", e.operatorEvents(ctx, r)),
		put("tools.json", tools),
		put("pool.json", operatorPool(pool)),
		e.writeOperatorOutputs(ctx, dir, r, sls, c),
		e.writeOperatorFiles(ctx, filepath.Join(dir, "files"), r, pool, sls, c),
	)
}

// operatorFailure is the failure's record as the agent reads it.
func operatorFailure(r *SharedSetup, sls []store.Slot) any {
	type slot struct {
		SetupSlot
		State string `json:"state"`
	}
	in := map[string]slot{}
	for _, sl := range sls {
		if m, ok := r.Slots[sl.Name]; ok {
			in[sl.Name] = slot{m, sl.State}
		}
	}
	return map[string]any{"pool": r.Pool, "causes": r.Causes(), "since": r.Since, "slots": in, "prs": slices.Sorted(maps.Keys(r.PRs)),
		"failed_tries_by_code": r.Tries, "last_try": r.LastTry, "config_or_build_changed_meanwhile": r.Changed, "a_person_repaired_meanwhile": r.Commanded}
}

// writeOperatorOutputs writes what the failing step printed, for each slot
// and PR of the failure that still has its error.
func (e *Engine) writeOperatorOutputs(ctx context.Context, dir string, r *SharedSetup, sls []store.Slot, c operatorCleaner) error {
	var errs []error
	put := func(name, text string) {
		if text != "" {
			errs = append(errs, fsx.WriteFileAtomic(filepath.Join(dir, name), []byte(c.output(text)), 0o600))
		}
	}
	for _, sl := range sls {
		if r.Has(sl.Name) {
			put("output-"+sl.Name+".txt", deref(sl.LastError))
		}
	}
	for label := range r.PRs {
		if pr, _, err := e.setups.prOf(ctx, label); err == nil {
			put("output-pr-"+strconv.Itoa(pr.Number)+".txt", deref(pr.LastError))
		}
	}
	return errors.Join(errs...)
}

// operatorEvent is an event as the agent reads it.
type operatorEvent struct {
	At      time.Time `json:"at"`
	Level   string    `json:"level"`
	Subject string    `json:"subject"`
	Kind    string    `json:"kind"`
	Message string    `json:"message,omitempty"`
}

// operatorEvents are the events of the pool and of r's slots and PRs since a
// day before it opened, oldest first.
func (e *Engine) operatorEvents(ctx context.Context, r *SharedSetup) []operatorEvent {
	subjects := []string{"pool:" + r.Pool}
	for _, n := range r.SlotNames() {
		subjects = append(subjects, "slot:"+n, "slot:"+n+":release")
	}
	for label := range r.PRs {
		subjects = append(subjects, "pr:"+label)
	}
	out := []operatorEvent{}
	for _, s := range subjects {
		evs, err := e.st.EventsBySubject(ctx, s, operatorEventsMax)
		if err != nil {
			e.warnUnlessStopped(ctx, err, "the operator agent's events", "subject", s)
			continue
		}
		for _, ev := range evs {
			if ev.At.Before(r.Since.Add(-operatorEvidenceBack)) {
				continue
			}
			o := operatorEvent{At: ev.At, Level: ev.Level, Subject: s, Kind: ev.Kind}
			if slices.Contains(operatorToldKinds, ev.Kind) {
				o.Message = ev.Message
			}
			out = append(out, o)
		}
	}
	slices.SortStableFunc(out, func(a, b operatorEvent) int { return a.At.Compare(b.At) })
	return out
}

// operatorPool is the pool's config without the values of its environment.
func operatorPool(p config.Pool) any {
	return map[string]any{"repo": p.Repo, "base": p.Base, "main_clone": p.MainClone, "slot_name": p.SlotName, "slot_path": p.SlotPath, "min": p.Min, "max": p.Max,
		"copy_files": p.CopyFiles, "strip_env": p.StripEnv, "mise_tools": p.MiseTools, "setup": p.Setup, "teardown": p.Teardown,
		"schema_paths": p.SchemaPaths, "reset_db": p.ResetDB, "post_checkout": p.PostCheckout, "post_checkout_paths": p.PostCheckoutPaths,
		"databases": p.Databases, "services": p.Services, "prepare": p.Prepare, "ready": p.Ready, "env_names": slices.Sorted(maps.Keys(p.Env))}
}

// operatorFiles are the files of a checkout that say which versions it
// wants: what the agent gets of it, beside the pool's scripts.
var operatorFiles = []string{"Gemfile", "Gemfile.lock", "package.json", "pnpm-lock.yaml", "yarn.lock", ".ruby-version", ".node-version",
	".tool-versions", "mise.toml"}

// operatorScripts are the relative paths the commands of pool's setup,
// reset_db and post_checkout name, most of which are no file.
func operatorScripts(pool config.Pool) []string {
	var out []string
	for _, line := range slices.Concat(pool.Setup, pool.ResetDB, pool.PostCheckout) {
		for _, w := range strings.FieldsFunc(line, func(r rune) bool { return unicode.IsSpace(r) || strings.ContainsRune(`;&|()<>='"`+"`", r) }) {
			w = strings.TrimPrefix(w, "./")
			if filepath.IsLocal(w) && path.Clean(w) == w && !slices.Contains(out, w) && !slices.Contains(operatorFiles, w) {
				out = append(out, w)
			}
		}
	}
	return out
}

// writeOperatorFiles copies, for each slot of the failure that has a
// checkout, operatorFiles and the pool's scripts into dir/<slot>/, as the
// commit at its HEAD has them. They come from git's objects, never the work
// tree, so no ignored or copied file and no link's target is among them. What
// a commit or a slot lacks is left out: nothing here fails the evidence but
// a write.
func (e *Engine) writeOperatorFiles(ctx context.Context, dir string, r *SharedSetup, pool config.Pool, sls []store.Slot, c operatorCleaner) error {
	scripts, left := operatorScripts(pool), operatorFilesAll
	for _, sl := range sls {
		if !r.Has(sl.Name) || sl.State == store.SlotRemoved || slots.IsFreedPath(sl.Path) || e.d.Git == nil {
			continue
		}
		head, err := e.d.Git.RevParse(ctx, sl.Path, "HEAD")
		if err != nil {
			continue
		}
		tree, err := e.d.Git.Tree(ctx, sl.Path, head, func(f string) bool { return slices.Contains(operatorFiles, f) || slices.Contains(scripts, f) })
		if err != nil {
			continue
		}
		files := slices.DeleteFunc(slices.Concat(operatorFiles, scripts), func(f string) bool { return !slices.Contains(tree.Files, f) })
		for _, f := range files[:min(len(files), operatorFilesMax)] {
			blob, err := e.d.Git.Blobs(ctx, sl.Path, head, []string{f}) // one at a time: a huge one fails alone
			text, ok := blob[f]
			if err != nil || !ok || !slices.Contains(operatorFiles, f) && !strings.HasPrefix(text, "#!") {
				continue
			}
			if text = c.text(text); len(text) > operatorFileMax {
				text = strings.ToValidUTF8(text[:operatorFileMax], "") + "\n(the rest is left out)\n"
			}
			if left -= len(text); left < 0 {
				return nil
			}
			to := filepath.Join(dir, sl.Name, filepath.FromSlash(f))
			if err := errors.Join(os.MkdirAll(filepath.Dir(to), 0o700), fsx.WriteFileAtomic(to, []byte(text), 0o600)); err != nil {
				return err
			}
		}
	}
	return nil
}
