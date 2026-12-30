package slots

// The exact tool versions a pool's checkouts run. A pool's mise_tools is a
// selector ("4", "4.0", "latest"), which mise resolves at every run to the
// newest installed match: on 2026-12-25 a round of another repository
// installed Ruby 4.1.0, and from that second every slot of every pool that
// asks for "4" ran it, though one pool's gems did not build on it. So magnum
// keeps, per pool and tool, the version it adopted (KVPoolTool) and renders
// that one. A newer installed match is only a candidate (ToolCandidate)
// until a trial in one free slot passed on it (TryTool, tool_trial.go).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/gitx"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// KVPoolTool holds the version of tool that pool repo's checkouts run
// (PoolTool as JSON).
func KVPoolTool(repo, tool string) string {
	return "pool." + strings.ToLower(repo) + ".tool." + tool
}

// KVPoolToolTrial holds the last failed trial of a newer version of tool in
// pool repo (ToolTrial as JSON).
func KVPoolToolTrial(repo, tool string) string {
	return "pool." + strings.ToLower(repo) + ".tool_trial." + tool
}

// PoolTool is the version of a tool a pool adopted (KVPoolTool).
type PoolTool struct {
	Version string    `json:"version"`
	Since   time.Time `json:"since,omitzero"`
	// Missing: the version is no longer installed, and the pool.tool_missing
	// event said so.
	Missing bool `json:"missing,omitempty"`
}

// ToolTrial is a failed trial of a tool version in a pool (KVPoolToolTrial).
type ToolTrial struct {
	Version string `json:"version"`
	// Cause is the failure's one line, with the step that failed first.
	Cause string `json:"cause"`
	// Fingerprint is that of the base's files a version depends on and of the
	// system it was tried on (toolFingerprint) at the commit tried: the version
	// is tried again only once it changed.
	Fingerprint string `json:"fingerprint"`
	// Machine is the system and architecture it failed on (thisMachine); ""
	// in a record of an older build. A failure elsewhere says nothing here:
	// the registry may have moved, and the version is tried at once
	// (elsewhere).
	Machine string `json:"machine,omitempty"`
	// At is the trial, or the last look that found the base unchanged.
	At time.Time `json:"at"`
	// Unproven: the failure says nothing about the version, or not yet: the
	// slot has not passed on the adopted one since (confirmTrial). The version
	// is tried again after toolRetryAfter whatever the fingerprint.
	Unproven bool `json:"unproven,omitempty"`
}

// thisMachine is the system and architecture magnum runs on.
const thisMachine = runtime.GOOS + "/" + runtime.GOARCH

// elsewhere reports whether t failed on another system than this one.
func (t ToolTrial) elsewhere() bool { return t.Machine != "" && t.Machine != thisMachine }

// toolRetryAfter spaces out the trials of one version in one pool, and the
// looks whether its base changed.
const toolRetryAfter = 24 * time.Hour

// toolListTimeout bounds one `mise ls`, which only reads.
const toolListTimeout = 30 * time.Second

// ToolSource resolves a pool's mise_tools to the versions its checkouts run.
type ToolSource struct {
	// Get reads a record of the registry (store.Store.GetKV).
	Get func(ctx context.Context, key string) (string, bool, error)
	// Store records what a pool adopts; nil records nothing: a dry run, an
	// eval replay.
	Store *store.Store
	Run   execx.Runner
	Git   *gitx.Client
	Mise  string // "" = "mise"
	Now   func() time.Time
}

// tools is the manager's ToolSource.
func (m *Manager) tools() ToolSource {
	s := ToolSource{Get: m.d.Store.GetKV, Store: m.d.Store, Run: m.d.Run, Git: m.git, Mise: m.mise, Now: m.now}
	if m.d.DryRun {
		s.Store = nil
	}
	return s
}

// openSelectorRe matches the selectors of more than one version that magnum
// resolves itself; any other ("4.0.10", "temurin-21", "ref:main") is
// rendered as the config has it. exactVersionRe matches the installed
// versions they select: a preview or another build is never one.
var (
	openSelectorRe = regexp.MustCompile(`^(?:latest|\d+(?:\.\d+)?)$`)
	exactVersionRe = regexp.MustCompile(`^\d+(?:\.\d+)*$`)
)

// selects reports whether version is a match of selector sel: any for
// "latest", else sel itself or a version below it ("4" selects 4.1.0 and
// not 40.0.1, "4.0" not 4.01.0).
func selects(sel, version string) bool {
	return exactVersionRe.MatchString(version) &&
		(sel == "latest" || version == sel || strings.HasPrefix(version, sel+"."))
}

// compareVersions orders two dotted versions by their numbers.
func compareVersions(a, b string) int {
	return slices.CompareFunc(strings.Split(a, "."), strings.Split(b, "."), func(x, y string) int {
		n, _ := strconv.Atoi(x)
		k, _ := strconv.Atoi(y)
		return cmp.Compare(n, k)
	})
}

// miseMatch is the installed version mise takes for sel, "" for none: the
// one spelled as sel, whatever else is newer, else the newest match.
func miseMatch(sel string, installed []string) string {
	if slices.Contains(installed, sel) {
		return sel
	}
	return newestMatch(sel, installed)
}

// newestMatch is the newest of installed that sel selects, "" for none.
func newestMatch(sel string, installed []string) string {
	best := ""
	for _, v := range installed {
		if selects(sel, v) && (best == "" || compareVersions(v, best) > 0) {
			best = v
		}
	}
	return best
}

// Versions is pool's mise_tools as its checkouts' local mise files get them:
// an open selector as the version the pool adopted, any other as it is. A
// tool with no adopted version, or one the selector no longer selects (the
// config changed), adopts the version the pool's base pins when it is
// installed and selected, else the one mise takes of those installed
// (miseMatch); with none installed the selector stays and nothing is
// recorded. A listing or a read of the base that fails is an error: the
// selector in its place would run whatever is installed next.
func (s ToolSource) Versions(ctx context.Context, pool config.Pool) (map[string]string, error) {
	if len(pool.MiseTools) == 0 {
		return nil, nil
	}
	out := maps.Clone(pool.MiseTools)
	for tool, sel := range pool.MiseTools {
		v, err := s.version(ctx, pool, tool, strings.TrimSpace(sel))
		if err != nil {
			return nil, err
		}
		if v != "" {
			out[tool] = v
		}
	}
	return out, nil
}

// version is the adopted version of tool that sel selects, "" when sel is
// rendered as it is.
func (s ToolSource) version(ctx context.Context, pool config.Pool, tool, sel string) (string, error) {
	key := KVPoolTool(pool.Repo, tool)
	open := openSelectorRe.MatchString(sel)
	rec, raw, err := s.adopted(ctx, pool.Repo, tool)
	if err != nil {
		return "", err
	}
	if open && selects(sel, rec.Version) {
		return rec.Version, nil
	}
	v := ""
	if open {
		installed, err := s.installed(ctx, tool)
		if err != nil {
			return "", err
		}
		pin, err := s.basePin(ctx, pool, tool)
		if err != nil {
			return "", err
		}
		if openSelectorRe.MatchString(pin) || exactVersionRe.MatchString(pin) {
			if p := miseMatch(pin, installed); selects(sel, p) {
				v = p
			}
		}
		v = cmp.Or(v, miseMatch(sel, installed))
	}
	if s.Store == nil {
		return v, nil
	}
	if v == "" {
		if raw != "" {
			_, err = s.Store.DeleteKVIf(ctx, key, raw)
		}
		return "", err
	}
	b, err := json.Marshal(PoolTool{Version: v, Since: s.now()})
	if err != nil {
		return "", err
	}
	var won bool
	if raw == "" {
		won, err = s.Store.AddKV(ctx, key, string(b))
	} else {
		won, err = s.Store.SetKVIf(ctx, key, raw, string(b))
	}
	if err != nil || won {
		return v, err
	}
	// Another render or a trial recorded one meanwhile: that one counts.
	if rec, _, err = s.adopted(ctx, pool.Repo, tool); err == nil && selects(sel, rec.Version) {
		v = rec.Version
	}
	return v, err
}

func (s ToolSource) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// adopted is the recorded version of tool in pool repo, and its raw record;
// zero for none, or one that cannot be read.
func (s ToolSource) adopted(ctx context.Context, repo, tool string) (PoolTool, string, error) {
	var rec PoolTool
	raw, err := readToolKV(ctx, s.Get, KVPoolTool(repo, tool), &rec)
	return rec, raw, err
}

// readToolKV reads key's JSON into v and returns it raw; "" for none.
func readToolKV(ctx context.Context, get func(ctx context.Context, key string) (string, bool, error), key string, v any) (string, error) {
	raw, _, err := get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("slots: %s: %w", key, err)
	}
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), v) // a broken record is as none, and is written over
	}
	return raw, nil
}

// installed lists the installed versions of tool with mise's own listing.
// It runs outside any checkout and offline, so it reads no project's config
// and nothing from the network, and installs nothing.
func (s ToolSource) installed(ctx context.Context, tool string) ([]string, error) {
	list, err := s.listInstalled(ctx, tool)
	var out []string
	for _, v := range list {
		out = append(out, v.Version)
	}
	return out, err
}

// installedTool is an installed version of a tool and its folder.
type installedTool struct {
	Version   string `json:"version"`
	Installed bool   `json:"installed"`
	Path      string `json:"install_path"`
}

func (s ToolSource) listInstalled(ctx context.Context, tool string) ([]installedTool, error) {
	res, err := s.Run.Run(ctx, execx.Cmd{
		Name: cmp.Or(s.Mise, "mise"), Args: []string{"-C", "/", "ls", "--installed", "--json", tool}, Dir: "/",
		Env: map[string]string{"MISE_OFFLINE": "1"}, Timeout: toolListTimeout, NoTTY: true, Label: "mise ls " + tool,
	})
	if err != nil {
		return nil, fmt.Errorf("slots: installed versions of %s: %w", tool, err)
	}
	var list []installedTool
	if err := json.Unmarshal(res.Stdout, &list); err != nil {
		return nil, fmt.Errorf("slots: installed versions of %s: mise ls --json: %w", tool, err)
	}
	return slices.DeleteFunc(list, func(v installedTool) bool { return !v.Installed }), nil
}

// toolPinFiles are the files at the base's root that pin a tool's version,
// in the order they win.
var toolPinFiles = []string{".mise.toml", "mise.toml", ".ruby-version"}

// HeadVersions is tools (Versions) for a checkout of head, a pull request's
// commit in pool's main clone. A tool whose pinned version the pull request
// itself changes, from what the commit it branched from base at pins, runs at
// the version head pins: on the pool's, the review would run what the pull
// request replaces. That version has to be installed, and the pool's selector
// has to select it, so a pin installs nothing and leaves the range the config
// allows; notes says of each tool what the slot runs and why. One spelled as
// a range ("1.20") stays out: PinTools takes it for a selector.
func (s ToolSource) HeadVersions(ctx context.Context, pool config.Pool, base, head string, tools map[string]string) (_ map[string]string, notes []string, _ error) {
	if len(pool.MiseTools) == 0 {
		return tools, nil, nil
	}
	fork, err := s.Git.MergeBase(ctx, pool.MainClone, base, head)
	if errors.Is(err, gitx.ErrNoMergeBase) {
		return tools, nil, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("slots: the versions %s pins: %w", textx.ShortSHA(head), err)
	}
	out := maps.Clone(tools)
	for _, tool := range slices.Sorted(maps.Keys(pool.MiseTools)) {
		sel := strings.TrimSpace(pool.MiseTools[tool])
		if !openSelectorRe.MatchString(sel) { // the config names one version
			continue
		}
		pin, err := s.pinAt(ctx, pool, head, tool)
		if err != nil {
			return nil, nil, err
		}
		was, err := s.pinAt(ctx, pool, fork, tool)
		if err != nil {
			return nil, nil, err
		}
		if pin == "" || pin == was || pin == tools[tool] || !openSelectorRe.MatchString(pin) && !exactVersionRe.MatchString(pin) {
			continue
		}
		installed, err := s.installed(ctx, tool)
		if err != nil {
			return nil, nil, err
		}
		switch v := miseMatch(pin, installed); {
		case v == "":
			notes = append(notes, fmt.Sprintf("it pins %s %s, which is not installed: the slot runs %s", tool, pin, tools[tool]))
		case !selects(sel, v):
			notes = append(notes, fmt.Sprintf("it pins %s %s, which mise_tools (%q) does not allow: the slot runs %s", tool, pin, sel, tools[tool]))
		case v != tools[tool] && openSelectorRe.MatchString(v):
			notes = append(notes, fmt.Sprintf("it pins %s %s, which reads as a range here: the slot runs %s", tool, pin, tools[tool]))
		case v != tools[tool]:
			notes = append(notes, fmt.Sprintf("it pins %s %s: the slot runs %s, not the pool's %s", tool, pin, v, tools[tool]))
			out[tool] = v
		}
	}
	return out, notes, nil
}

// basePin is the version of tool that the pool's base pins ("" for none).
func (s ToolSource) basePin(ctx context.Context, pool config.Pool, tool string) (string, error) {
	return s.pinAt(ctx, pool, "origin/"+pool.Base, tool)
}

// pinAt is the version of tool that the files of rev, a commit in pool's main
// clone, pin ("" for none).
func (s ToolSource) pinAt(ctx context.Context, pool config.Pool, rev, tool string) (string, error) {
	for _, name := range toolPinFiles {
		if name == ".ruby-version" && tool != "ruby" {
			continue
		}
		ok, err := s.Git.HasFile(ctx, pool.MainClone, rev, name)
		if err != nil {
			return "", fmt.Errorf("slots: the %s %s pins: %w", tool, rev, err)
		}
		if !ok {
			continue
		}
		text, err := s.Git.FileAt(ctx, pool.MainClone, rev, name)
		if err != nil {
			return "", fmt.Errorf("slots: the %s %s pins: %w", tool, rev, err)
		}
		pin := strings.TrimPrefix(strings.TrimSpace(text), "ruby-")
		if name != ".ruby-version" {
			pin = miseToolVersions([]byte(text))[tool]
		}
		if pin != "" {
			return pin, nil
		}
	}
	return "", nil
}

// miseToolVersions reads the [tools] of a mise file: a tool's version as a
// string, the first of a list, or a table's version; "" for a tool in
// another shape. A file that does not parse gives none.
func miseToolVersions(b []byte) map[string]string {
	var doc struct {
		Tools map[string]any `toml:"tools"`
	}
	if _, err := toml.Decode(string(b), &doc); err != nil {
		return nil
	}
	out := map[string]string{}
	for tool, v := range doc.Tools {
		if list, ok := v.([]any); ok && len(list) > 0 {
			v = list[0]
		}
		if t, ok := v.(map[string]any); ok {
			v = t["version"]
		}
		out[tool], _ = v.(string)
	}
	return out
}

// toolFingerprint is the hash of what decides whether a tool version works in
// the checkout dir at rev: its lockfiles and version pins, and the system and
// architecture here, since the registry may have moved from another machine.
func (m *Manager) toolFingerprint(ctx context.Context, dir, rev string) (string, error) {
	files, err := m.git.TreeFiles(ctx, dir, rev, slices.Concat(LockFiles, toolPinFiles)...)
	if err != nil {
		return "", err
	}
	return hashLines(append(files, thisMachine)), nil
}

// PinTools writes the adopted version into the local mise file of each slot
// of pool in use that still names a selector for one of its mise_tools, as slots checked out
// before their pool's versions were exact do: a continued round runs no
// checkout, so it would run whatever is installed next. A slot that is
// pinned, held or a person's (GuardLive) waits for the next call, and a file
// magnum did not render is left alone.
func (m *Manager) PinTools(ctx context.Context, pool config.Pool) error {
	list, err := m.d.Store.ListSlots(ctx, store.SlotFilter{RepoFullName: pool.Repo, Kind: store.SlotKindPool})
	if err != nil {
		return err
	}
	tools, err := m.tools().Versions(ctx, pool)
	if err != nil {
		return err
	}
	var errs []error
	for _, sl := range list {
		if !slices.Contains([]string{store.SlotClaimed, store.SlotBusy, store.SlotHeld}, sl.State) {
			continue
		}
		if err := m.pinTools(ctx, sl, pool, tools); err != nil {
			if _, held := AsHold(err); !held {
				errs = append(errs, fmt.Errorf("slots: the tool versions of %s: %w", sl.Name, err))
			}
		}
	}
	return errors.Join(errs...)
}

// pinTools writes sl's file as a checkout renders it (slotMiseFile) when one
// of tools is still at an open selector there and nothing else would change: a
// round may be at work in the slot, whose installs are for the rest of its
// file. Any other difference waits for the next checkout.
func (m *Manager) pinTools(ctx context.Context, sl store.Slot, pool config.Pool, tools map[string]string) error {
	b, err := readRendered(sl.Path, MiseLocalName(sl.MainClone))
	if err != nil {
		return err
	}
	have, open := miseToolVersions(b), map[string]string{}
	for tool, version := range tools {
		if v := have[tool]; openSelectorRe.MatchString(v) && v != version {
			open[tool] = version
		}
	}
	if len(open) == 0 {
		return nil
	}
	pinned, err := RenderMiseLocal(b, nil, nil, open)
	if err != nil {
		return err
	}
	if out, err := slotMiseFile(sl, pool, tools); err != nil || !bytes.Equal(out, pinned) {
		return err
	}
	if err := m.GuardLive(ctx, sl); err != nil {
		return err
	}
	return m.renderMiseFile(ctx, sl, pool, tools)
}

// readRendered reads the mise file name of checkout; nil when there is none
// or magnum did not render it. One over pinFileMax is an error.
func readRendered(checkout, name string) ([]byte, error) {
	root, err := os.OpenRoot(checkout)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	if ok, err := renderedByMagnum(root, name); err != nil || !ok {
		return nil, err
	}
	f, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, pinFileMax+1))
	if err == nil && len(b) > pinFileMax {
		err = fmt.Errorf("%s is larger than %d bytes", name, pinFileMax)
	}
	return b, err
}

// ToolCandidate is an installed version of a pool's tool that a trial may
// adopt (TryTool): newer than From, the adopted one.
type ToolCandidate struct{ Tool, Version, From string }

// ToolCandidate finds the next version of one of pool's mise_tools to try:
// the newest installed match of its selector, when it is newer than the
// adopted one and no trial of it failed within toolRetryAfter (TryTool then
// looks whether the base changed since). ok is false when there is
// none. On the way it adopts a version for a tool that has none, and says
// once (pool.tool_missing) when an adopted version is no longer installed:
// that one stays, since the base works on it, and mise installs it again.
func (m *Manager) ToolCandidate(ctx context.Context, pool config.Pool) (c ToolCandidate, ok bool, err error) {
	s := m.tools()
	for _, tool := range slices.Sorted(maps.Keys(pool.MiseTools)) {
		sel := strings.TrimSpace(pool.MiseTools[tool])
		if !openSelectorRe.MatchString(sel) {
			continue
		}
		from, err := s.version(ctx, pool, tool, sel)
		if err != nil {
			return ToolCandidate{}, false, err
		}
		if from == "" {
			continue
		}
		installed, err := s.installed(ctx, tool)
		if err != nil {
			return ToolCandidate{}, false, err
		}
		if err := m.noteMissingTool(ctx, pool, tool, slices.Contains(installed, from)); err != nil {
			return ToolCandidate{}, false, err
		}
		v := newestMatch(sel, installed)
		if v == "" || compareVersions(v, from) <= 0 {
			continue
		}
		t, err := m.failedTrial(ctx, pool, tool, v)
		if err != nil {
			return ToolCandidate{}, false, err
		}
		if t == nil || !m.now().Before(t.At.Add(toolRetryAfter)) {
			return ToolCandidate{Tool: tool, Version: v, From: from}, true, nil
		}
	}
	return ToolCandidate{}, false, nil
}

// noteMissingTool records whether the adopted version of tool is installed,
// with one event when it no longer is.
func (m *Manager) noteMissingTool(ctx context.Context, pool config.Pool, tool string, installed bool) error {
	rec, raw, err := m.tools().adopted(ctx, pool.Repo, tool)
	if err != nil || raw == "" || rec.Missing == !installed {
		return err
	}
	rec.Missing = !installed
	b, err := json.Marshal(rec)
	if err != nil {
		return err
	}
	won, err := m.d.Store.SetKVIf(ctx, KVPoolTool(pool.Repo, tool), raw, string(b))
	if err != nil || !won || installed {
		return err
	}
	m.event(ctx, "pool:"+pool.Repo, "warn", "pool.tool_missing", fmt.Sprintf(
		"%s %s, which the slots of %s run, is no longer installed: they stay on it, and mise installs it again at its next use",
		tool, rec.Version, pool.Repo))
	return nil
}

// failedTrial is the recorded failure of version on this machine; nil for
// none, and for one of another machine (ToolTrial.elsewhere), which no proof
// here may confirm either.
func (m *Manager) failedTrial(ctx context.Context, pool config.Pool, tool, version string) (*ToolTrial, error) {
	var t ToolTrial
	if _, err := readToolKV(ctx, m.d.Store.GetKV, KVPoolToolTrial(pool.Repo, tool), &t); err != nil || t.Version != version || t.elsewhere() {
		return nil, err
	}
	return &t, nil
}

// adoptTool makes version the one pool's checkouts run, from their next
// render on.
func (m *Manager) adoptTool(ctx context.Context, pool config.Pool, tool, version string) error {
	b, err := json.Marshal(PoolTool{Version: version, Since: m.now()})
	if err != nil {
		return err
	}
	return errors.Join(m.d.Store.SetKV(ctx, KVPoolTool(pool.Repo, tool), string(b)),
		m.d.Store.DeleteKV(ctx, KVPoolToolTrial(pool.Repo, tool)))
}

// ToolNote is what `magnum status` and doctor say of a version that does not
// work in a pool.
func ToolNote(repo, tool, version, cause, stay string) string {
	return fmt.Sprintf("%s %s does not work for %s yet (%s): slots stay on %s", tool, version, repo, cause, stay)
}

// ToolNotes are the notes of pool's failed trials that still hold a newer
// version back (ToolNote), in the tools' order. One that failed on another
// machine holds nothing back here.
func ToolNotes(ctx context.Context, st *store.Store, pool config.Pool) ([]string, error) {
	var out []string
	for _, tool := range slices.Sorted(maps.Keys(pool.MiseTools)) {
		sel := strings.TrimSpace(pool.MiseTools[tool])
		var rec PoolTool
		var t ToolTrial
		if _, err := readToolKV(ctx, st.GetKV, KVPoolTool(pool.Repo, tool), &rec); err != nil {
			return nil, err
		}
		if _, err := readToolKV(ctx, st.GetKV, KVPoolToolTrial(pool.Repo, tool), &t); err != nil {
			return nil, err
		}
		if !openSelectorRe.MatchString(sel) || t.Unproven || t.elsewhere() || !selects(sel, t.Version) || !selects(sel, rec.Version) ||
			compareVersions(t.Version, rec.Version) <= 0 {
			continue
		}
		out = append(out, ToolNote(pool.Repo, tool, t.Version, t.Cause, rec.Version))
	}
	return out, nil
}
