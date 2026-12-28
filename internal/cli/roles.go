package cli

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/textx"
)

const rolesUsage = "[--repo owner/name] [--kinds] [--factory] [--json]"

// rolesFactoryHeader is the line above the factory's roles.
const rolesFactoryHeader = "factory: the agents of `magnum factory` ([[factory.role]])"

type rolesOpts struct {
	repo                 string
	kinds, factory, json bool
}

func newRolesCmd(c *Context) *cobra.Command {
	var o rolesOpts
	cmd := newCommand(groupInspect, "roles "+rolesUsage, "the effective review roles per watch (--kinds: the agent CLIs magnum drives)",
		"Print the review roles each [[watch]] runs, resolved from [[role]], [pipeline] spend (or the role's kind's own spend) and its [spend.<level>] table, and the built-in defaults: name, kind, "+
			"runs, model, effort, the rounds one session serves (max_session_rounds), capture, report file, initial prompt (and whether prompts_dir or the embedded copy "+
			"provides it), the roles it runs after, the judge and the aliases --role accepts, then the fallback judge that takes over a PR "+
			"the judge's kind refuses ([pipeline] judge_fallback as it resolves for the watch); the first line names prompts_dir and "+
			"the spend level, with each kind whose own [kinds.<name>] spend differs. The factory's roles ([[factory.role]]) follow "+
			"the watches, at the same spend levels: name, kind, model, effort, prompt and what the agent does. --repo shows "+
			"the review roles of the watch covering one repository, --factory the factory's roles alone. --kinds prints the "+
			"[kinds.<name>] specs instead: wrapper mode, login check, the resume, model, effort, subagents, MCP-off and name "+
			"args, the session source and the command line each role starts with. --json prints the resolved roles (or kinds, "+
			"or with --factory the factory's roles) as JSON keyed like config.toml.",
		func(pos []string) int { return runRoles(c, o, pos) })
	fs := cmd.Flags()
	fs.StringVar(&o.repo, "repo", "", "only the watch covering this repository (owner/name or name)")
	fs.BoolVar(&o.kinds, "kinds", false, "print the agent kinds ([kinds.<name>]) instead of the roles")
	fs.BoolVar(&o.factory, "factory", false, "print the factory's roles ([[factory.role]]) alone")
	fs.BoolVar(&o.json, "json", false, "print JSON")
	_ = cmd.RegisterFlagCompletionFunc("repo", completeFlag(c.completeRepos))
	return cmd
}

// rolesGroup is the roles of one watch (or of a repository no watch covers).
type rolesGroup struct {
	Watch *config.Watch
	Repo  string // --repo, when given
	Roles []config.Role
}

func runRoles(c *Context, o rolesOpts, pos []string) int {
	if len(pos) > 0 {
		return inspUsage(c, "roles", "unexpected argument "+pos[0], rolesUsage)
	}
	if err := c.LoadConfig(); err != nil {
		fmt.Fprintln(c.Stderr, err)
		return 1
	}
	cfg := c.Config
	if o.factory && (o.kinds || o.repo != "") {
		return inspUsage(c, "roles", "--factory prints the factory's roles; it takes neither --repo nor --kinds", rolesUsage)
	}
	if o.kinds {
		return rolesKinds(c, cfg, o)
	}
	if o.factory {
		if o.json {
			return rolesFactoryJSON(c, cfg)
		}
		rolesRender(c.Stdout, cfg, nil, true)
		return 0
	}
	var groups []rolesGroup
	switch {
	case o.repo != "":
		full, err := rolesRepo(cfg, o.repo)
		if err != nil {
			return inspUsage(c, "roles", err.Error(), rolesUsage)
		}
		w := cfg.WatchFor(full)
		groups = append(groups, rolesGroup{Watch: w, Repo: full, Roles: cfg.RolesFor(w)})
	case len(cfg.Watches) == 0:
		groups = append(groups, rolesGroup{Roles: cfg.RolesFor(nil)})
	default:
		for i := range cfg.Watches {
			w := &cfg.Watches[i]
			groups = append(groups, rolesGroup{Watch: w, Roles: cfg.RolesFor(w)})
		}
	}
	if o.json {
		return rolesJSON(c, cfg, groups)
	}
	rolesRender(c.Stdout, cfg, groups, o.repo == "")
	return 0
}

// rolesRepo normalizes --repo: owner/name, or a name in daemon.default_repo's
// owner.
func rolesRepo(cfg *config.Config, s string) (string, error) { return repoArg(cfg, "--repo ", s) }

// repoArg normalizes a repository argument: owner/name, or a name in
// daemon.default_repo's owner. An error names it after label ("--repo ",
// or "" for a positional one).
func repoArg(cfg *config.Config, label, s string) (string, error) {
	owner, name, ok := strings.Cut(s, "/")
	if !ok {
		def, _, _ := strings.Cut(cfg.Daemon.DefaultRepo, "/")
		if def == "" {
			return "", fmt.Errorf("%s%s: want owner/name (no daemon.default_repo to take the owner from)", label, s)
		}
		owner, name = def, s
	}
	if owner == "" || name == "" || strings.Contains(name, "/") {
		return "", fmt.Errorf("%s%s: want owner/name or name", label, s)
	}
	return owner + "/" + name, nil
}

// rolesIsDir reports whether path is a directory.
func rolesIsDir(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

// rolesHeader is the line above a watch's roles.
func rolesHeader(g rolesGroup) string {
	w := g.Watch
	if w == nil {
		if g.Repo != "" {
			return g.Repo + ": no [[watch]] covers it; a PR added with `magnum review` runs every role"
		}
		return "every role (no [[watch]] configured)"
	}
	repos := "*"
	if len(w.Include) > 0 {
		repos = strings.Join(w.Include, ",")
	}
	h := fmt.Sprintf("watch %s/%s", w.Owner, repos)
	if len(w.Exclude) > 0 {
		h += " (excluding " + strings.Join(w.Exclude, ",") + ")"
	}
	if g.Repo != "" {
		h = g.Repo + ": " + h
	}
	if w.Identity != "" {
		h += ", posts as " + w.Identity
	}
	if len(w.Roles) == 0 {
		return h + ", every role"
	}
	return h + ", roles " + strings.Join(w.Roles, ", ")
}

// rolesPrompt describes a role's initial prompt: the file and its source;
// "-" for a shell role driven by its command.
func rolesPrompt(cfg *config.Config, r config.Role) (name, source string) {
	name = r.PromptFile(config.PromptInitial)
	if name == "" {
		return "-", ""
	}
	p, err := cfg.RolePrompt(r, config.PromptInitial)
	switch {
	case err != nil:
		return name, "missing"
	case p.Embedded:
		return name, "embedded"
	}
	return name, "prompts_dir"
}

// rolesSpend is the header's spend level: [pipeline] spend, then each kind
// whose own level ([kinds.<name>] spend) differs, in kind name order, e.g.
// "high (codex: low)".
func rolesSpend(cfg *config.Config) string {
	spend := cmp.Or(cfg.Pipeline.Spend, config.SpendMedium)
	var own []string
	for _, name := range cfg.KindNames() {
		if lvl := cfg.SpendLevel(name); lvl != spend {
			own = append(own, name+": "+lvl)
		}
	}
	if len(own) == 0 {
		return spend
	}
	return spend + " (" + strings.Join(own, ", ") + ")"
}

// rolesRender prints the header line, each group's review roles and, when
// factory, the factory's roles last.
func rolesRender(w io.Writer, cfg *config.Config, groups []rolesGroup, factory bool) {
	// The header: where the prompts come from and the spend level the roles'
	// models and efforts follow (the MODEL and EFFORT columns show the result).
	dir, prompts := cfg.Pipeline.PromptsDir, ""
	switch {
	case dir == "":
		prompts = "none (embedded prompts only)"
	case !rolesIsDir(dir):
		prompts = inspTilde(dir) + " (missing: embedded prompts only)"
	default:
		prompts = inspTilde(dir)
	}
	fmt.Fprintf(w, "prompts_dir: %s; spend: %s\n", prompts, rolesSpend(cfg))
	for _, g := range groups {
		fmt.Fprintf(w, "\n%s\n", rolesHeader(g))
		if len(g.Roles) == 0 {
			fmt.Fprintln(w, "  no roles")
			continue
		}
		tw := inspTable(w)
		fmt.Fprintln(tw, "  NAME\tKIND\tRUNS\tMODEL\tEFFORT\tSESSION\tCAPTURE\tOUTPUT\tPROMPT\tAFTER\tJUDGE\tALIASES")
		var commands []string
		for _, r := range g.Roles {
			kind := r.Kind
			if r.IsShell() && r.Tool != "" {
				kind += ":" + r.Tool
			}
			prompt, src := rolesPrompt(cfg, r)
			if src != "" {
				prompt += " (" + src + ")"
			}
			judge := ""
			if r.Judge {
				judge = "yes"
			}
			session := "" // the rounds one session serves (max_session_rounds); "-" = no limit
			if r.MaxSessionRounds > 0 {
				session = textx.Count(r.MaxSessionRounds, "round", "rounds")
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", r.Name, kind, inspOrDash(r.Runs), inspOrDash(cfg.RoleModel(r)), inspOrDash(r.Effort),
				inspOrDash(session), r.Capture, r.ReportFile(), prompt, inspOrDash(strings.Join(r.After, ",")), inspOrDash(judge), inspOrDash(strings.Join(r.Aliases, ",")))
			if r.IsShell() && r.Command != "" {
				commands = append(commands, fmt.Sprintf("  %s runs: %s", r.Name, strings.Join(append([]string{r.Command}, r.Args...), " ")))
			}
		}
		tw.Flush()
		for _, line := range commands {
			fmt.Fprintln(w, line)
		}
		fmt.Fprintln(w, rolesFallbackLine(cfg, g.Watch))
	}
	if factory {
		rolesFactoryRender(w, cfg)
	}
}

// rolesFactoryRender prints the factory's roles as their spend level
// resolves them (config.Config.Factory.Roles): what the agent runs on and
// what it does.
func rolesFactoryRender(w io.Writer, cfg *config.Config) {
	fmt.Fprintf(w, "\n%s\n", rolesFactoryHeader)
	if len(cfg.Factory.Roles) == 0 {
		fmt.Fprintln(w, "  no roles")
		return
	}
	tw := inspTable(w)
	fmt.Fprintln(tw, "  NAME\tKIND\tMODEL\tEFFORT\tPROMPT\tDOING")
	for _, r := range cfg.Factory.Roles {
		prompt, src := rolesPrompt(cfg, r)
		if src != "" {
			prompt += " (" + src + ")"
		}
		fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", r.Name, r.Kind, inspOrDash(cfg.RoleModel(r)), inspOrDash(r.Effort), prompt, inspOrDash(r.Doing))
	}
	tw.Flush()
}

// rolesFactoryJSON prints the factory's roles as JSON keyed like
// config.toml, each with its prompt's source.
func rolesFactoryJSON(c *Context, cfg *config.Config) int {
	out := make([]json.RawMessage, 0, len(cfg.Factory.Roles))
	for _, r := range cfg.Factory.Roles {
		_, src := rolesPrompt(cfg, r)
		out = append(out, tomlJSON(r, "prompt_source", src))
	}
	if err := writeJSON(c.Stdout, out); err != nil {
		fmt.Fprintln(c.Stderr, err)
		return 1
	}
	return 0
}

// rolesFallbackLine names the judge that takes over a PR of watch w (nil: a
// PR no watch covers) after its judge's kind refused one, as it resolves
// (config.Config.JudgeFallbackFor: the built-in default is off where it
// does not fit).
func rolesFallbackLine(cfg *config.Config, w *config.Watch) string {
	if name := cfg.JudgeFallbackName(w); name != "" {
		return "  fallback judge: " + name + " (takes over a PR the judge's kind refuses)"
	}
	return "  fallback judge: none (a PR the judge's kind refuses is never reviewed again)"
}

func rolesJSON(c *Context, cfg *config.Config, groups []rolesGroup) int {
	type group struct {
		Watch   string            `json:"watch,omitempty"`
		Include []string          `json:"include,omitempty"`
		Exclude []string          `json:"exclude,omitempty"`
		Repo    string            `json:"repo,omitempty"`
		Roles   []json.RawMessage `json:"roles"`
		// JudgeFallback is the fallback judge as it resolves for the
		// watch; "" = none.
		JudgeFallback string `json:"judge_fallback"`
	}
	out := make([]group, 0, len(groups))
	for _, g := range groups {
		gj := group{Repo: g.Repo, Roles: []json.RawMessage{}, JudgeFallback: cfg.JudgeFallbackName(g.Watch)}
		if g.Watch != nil {
			gj.Watch, gj.Include, gj.Exclude = g.Watch.Owner, g.Watch.Include, g.Watch.Exclude
		}
		for _, r := range g.Roles {
			_, src := rolesPrompt(cfg, r)
			gj.Roles = append(gj.Roles, tomlJSON(r, "prompt_source", src))
		}
		out = append(out, gj)
	}
	if err := writeJSON(c.Stdout, out); err != nil {
		fmt.Fprintln(c.Stderr, err)
		return 1
	}
	return 0
}

// rolesKindNames lists the agent kinds of the configured roles
// (config.Role.AgentKind; a shell role's tool counts), in [[role]] order.
func rolesKindNames(cfg *config.Config) []string {
	var out []string
	for _, r := range cfg.AllRoles() { // the judge in reserve too: its kind must work when it takes over
		if k := r.AgentKind(); k != "" && k != config.KindShell && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// rolesAllKinds lists the kinds of the configured roles first, then every
// other declared kind (sorted). Without a config: the built-in kinds.
func rolesAllKinds(cfg *config.Config) []string {
	if cfg == nil {
		cfg = config.Defaults()
	}
	out := rolesKindNames(cfg)
	for _, k := range cfg.KindNames() {
		if !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	return out
}

// rolesJudgeName is the judge role every watch shares, for help lines; ""
// when there is no config or the watches' judges differ.
func rolesJudgeName(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	if len(cfg.Watches) == 0 {
		return cfg.JudgeFor(nil).Name
	}
	name := ""
	for i := range cfg.Watches {
		j := cfg.JudgeFor(&cfg.Watches[i]).Name
		if name != "" && j != name {
			return ""
		}
		name = j
	}
	return name
}

// rolesLoginCommand is the command that logs an agent kind's CLI in.
func rolesLoginCommand(kind string) string {
	switch kind {
	case config.KindCodex:
		return "codex login"
	case config.KindClaude:
		return "claude auth login"
	}
	return kind + " login"
}

// rolesUsers lists the roles that run an agent kind.
func rolesUsers(cfg *config.Config, kind string) []string {
	var out []string
	for _, r := range cfg.AllRoles() {
		if r.AgentKind() == kind {
			out = append(out, r.Name)
		}
	}
	return out
}

func rolesKinds(c *Context, cfg *config.Config, o rolesOpts) int {
	if o.repo != "" {
		return inspUsage(c, "roles", "--repo selects roles; it does not apply to --kinds", rolesUsage)
	}
	kinds := rolesAllKinds(cfg)
	if o.json {
		type kindJSON struct {
			Name   string          `json:"name"`
			UsedBy []string        `json:"used_by"`
			Spec   json.RawMessage `json:"spec"`
		}
		out := make([]kindJSON, 0, len(kinds))
		for _, name := range kinds {
			k, _ := cfg.KindSpec(name)
			out = append(out, kindJSON{Name: name, UsedBy: append([]string{}, rolesUsers(cfg, name)...), Spec: tomlJSON(k)})
		}
		if err := writeJSON(c.Stdout, out); err != nil {
			fmt.Fprintln(c.Stderr, err)
			return 1
		}
		return 0
	}
	w := c.Stdout
	args := func(group []string) string { return inspOrDash(strings.Join(group, " ")) }
	for i, name := range kinds {
		k, _ := cfg.KindSpec(name)
		users := rolesUsers(cfg, name)
		if i > 0 {
			fmt.Fprintln(w)
		}
		head := name
		if len(users) > 0 {
			head += " (used by " + strings.Join(users, ", ") + ")"
		} else {
			head += " (no role uses it)"
		}
		fmt.Fprintln(w, head)
		login := "none"
		if k.LoginCheck != "" {
			ok := k.LoginOK
			if ok == "" {
				ok = "exit status 0"
			}
			login = k.LoginCheck + " (logged in: " + ok + "; fix: " + rolesLoginCommand(name) + ")"
		}
		wrapper := k.Wrapper
		switch wrapper {
		case config.WrapperAuto:
			shell := execx.LoginShell()
			if probe, ok := agents.WrapperProbe(shell, name); ok {
				wrapper += " (" + filepath.Base(shell) + " -ic '" + probe + "': a function or alias is a wrapper and gets no args)"
			} else {
				wrapper += " (the login shell " + shell + " is neither zsh nor bash: no wrapper)"
			}
		case config.WrapperBypass:
			wrapper += " (unset -f " + name + "; unalias " + name + " in the pane before every launch and resume: the binary runs with magnum's args alone)"
		}
		tw := inspTable(w)
		fmt.Fprintf(tw, "  wrapper:\t%s\n", wrapper)
		fmt.Fprintf(tw, "  login:\t%s\n", login)
		fmt.Fprintf(tw, "  resume:\t%s\n", args(k.Resume))
		fmt.Fprintf(tw, "  model:\t%s\n", args(k.Model))
		fmt.Fprintf(tw, "  effort:\t%s\n", args(k.Effort))
		fmt.Fprintf(tw, "  subagents:\t%s (none: %s)\n", args(k.Subagents), args(k.NoSubagents))
		var mcpOff []string
		if k.MCPOff && len(k.MCPStrict) > 0 {
			what := " (none of your MCP servers load)"
			if len(k.MCPDisable) > 0 {
				what = " (once, whatever the servers' names)" // e.g. Codex's apps connector, which no config table names
			}
			mcpOff = append(mcpOff, args(k.MCPStrict)+what)
		}
		if k.MCPOff && len(k.MCPDisable) > 0 {
			mcpOff = append(mcpOff, args(k.MCPDisable)+" per MCP server of the Codex config (allowed: "+inspOrDash(strings.Join(k.MCPAllow, ", "))+")")
		}
		if k.MCPOff && len(k.PluginDisable) > 0 {
			mcpOff = append(mcpOff, args(k.PluginDisable)+" per installed Codex plugin (allowed: "+inspOrDash(strings.Join(k.PluginAllow, ", "))+")")
		}
		mcp := "- (the MCP servers of the CLI's config load)"
		if len(mcpOff) > 0 {
			mcp = strings.Join(mcpOff, "; ")
		}
		fmt.Fprintf(tw, "  mcp:\t%s\n", mcp)
		project := "-"
		if paths, effect, docs, docsEffect, servers := agents.ProjectRule(name); paths != "" {
			if len(k.ProjectUntrust) > 0 || servers && k.ProjectMCP == config.ProjectMCPOff && len(k.MCPDisable) > 0 {
				project = "- (a changed " + paths + " loads)"
				if len(k.ProjectUntrust) > 0 {
					project = args(k.ProjectUntrust) + " when the PR changes " + paths + " (" + effect + ")"
					if docs != "" && len(k.ProjectDocsOff) > 0 {
						project += "; " + args(k.ProjectDocsOff) + " instead when it changes only " + docs + " (" + docsEffect + ")"
					}
				}
				if servers {
					project += "; else its MCP servers: " + k.ProjectMCP
					if k.ProjectMCP == config.ProjectMCPOff && (len(k.MCPDisableURL) > 0 || len(k.MCPDisableCommand) > 0) {
						// The transport a server only the checkout declares gets before mcp_disable.
						project += " (first " + args(k.MCPDisableURL) + " for a url server and " + args(k.MCPDisableCommand) +
							" for a command server that your config does not declare)"
					}
				}
			}
		}
		fmt.Fprintf(tw, "  project:\t%s\n", project)
		fmt.Fprintf(tw, "  name:\t%s\n", args(k.Name))
		fmt.Fprintf(tw, "  rename:\t%s\n", inspOrDash(k.Rename))
		fmt.Fprintf(tw, "  start:\t%s\n", args(k.Start))
		fmt.Fprintf(tw, "  args:\t%s\n", args(k.Args))
		noDaemon := "-"
		if k.NoDaemonFlag() != "" {
			noDaemon = args(k.NoDaemon) + " (every launch and resume, a wrapper's too, when the CLI's help lists " + k.NoDaemonFlag() +
				"; `magnum doctor` says whether yours does)"
		}
		fmt.Fprintf(tw, "  no daemon:\t%s\n", noDaemon)
		fmt.Fprintf(tw, "  session:\t%s\n", k.SessionSource)
		fmt.Fprintf(tw, "  permission prompts:\t%s\n", inspOrDash(k.OnPermissionPrompt))
		fmt.Fprintf(tw, "  model switch:\t%s\n", rolesModelSwitch(k))
		for _, r := range cfg.AllRoles() {
			if r.IsShell() || r.Kind != name {
				continue
			}
			// As a CLI whose help lists the no_daemon flag gets it (the line above says when).
			argv := k.Argv(config.LaunchArgs{Title: config.PlaceholderTitle, Model: r.Model, Effort: r.Effort,
				Subagents: r.MaxSubagents, Wrapper: k.Wrapper == config.WrapperTrue, NoDaemon: true, Extra: r.Args})
			fmt.Fprintf(tw, "  starts %s:\t%s\n", r.Name, strings.Join(append([]string{name}, argv...), " "))
		}
		tw.Flush()
	}
	return 0
}

// rolesModelSwitch is the kind's "model switch:" line: the command typed
// when a model hits its own limit, the fallbacks in order, the kind's
// default model and the argument that switches back to the CLI's default;
// "-" when the kind cannot switch (such a limit pauses the kind instead).
func rolesModelSwitch(k config.Kind) string {
	if k.SwitchModel == "" {
		return "- (a model limit pauses the kind)"
	}
	return fmt.Sprintf("%s, fallbacks %s, default_model %s, reset_model %s", k.SwitchModel,
		inspOrDash(strings.Join(k.FallbackModels, ", ")), inspOrDash(k.DefaultModel), inspOrDash(k.ResetModel))
}

// tomlJSON encodes a config struct as a JSON object keyed by its toml tags
// in field order (nested structs alike, a config.Duration as its string),
// followed by the extra key/value pairs.
func tomlJSON(v any, extra ...string) json.RawMessage {
	var enc func(rv reflect.Value, extra []string) []byte
	enc = func(rv reflect.Value, extra []string) []byte {
		if d, ok := reflect.TypeAssert[config.Duration](rv); ok {
			b, _ := json.Marshal(d.String())
			return b
		}
		if rv.Kind() != reflect.Struct {
			b, _ := json.Marshal(rv.Interface())
			return b
		}
		var b bytes.Buffer
		b.WriteByte('{')
		n := 0
		key := func(k string) {
			if n > 0 {
				b.WriteByte(',')
			}
			n++
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
		}
		t := rv.Type()
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("toml"), ",")
			if !f.IsExported() || name == "" || name == "-" {
				continue
			}
			key(name)
			b.Write(enc(rv.Field(i), nil))
		}
		for i := 0; i+1 < len(extra); i += 2 {
			key(extra[i])
			vb, _ := json.Marshal(extra[i+1])
			b.Write(vb)
		}
		b.WriteByte('}')
		return b.Bytes()
	}
	return enc(reflect.ValueOf(v), extra)
}
