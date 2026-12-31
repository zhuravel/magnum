package config

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/terminal"
)

// Kind is a [kinds.<name>] block: how magnum drives one agent CLI that herdr
// knows by that name (`herdr agent start --kind <name>`). User blocks are
// merged key by key onto DefaultKinds (a key that is not set keeps the
// default); a name without a default starts from DefaultHealthPatterns,
// wrapper "auto" and session_source "herdr". KindSpec returns the result.
//
// herdr types the command into the pane's shell, so the CLI may be a zsh
// wrapper function or alias that adds its own flags. The launch argv is
// built by Argv in this order: Resume (resumed sessions only), Name (when a
// title is known), Model (the role's model, else DefaultModel), Effort
// (when the role sets it), Subagents or NoSubagents (when the role sets
// max_subagents), ToolOutput (when ToolOutputLimit is set; ToolOutputArgs),
// MCPStrict and MCPDisable per MCP server to turn off and
// ProjectUntrust for a checkout whose project config (.codex/ and
// AGENTS.md; .claude/, .mcp.json, CLAUDE.md and AGENTS.md) the PR changes,
// or ProjectDocsOff when it changes only the instruction files
// (ConfigOffArgs), NoDaemon (when the CLI takes it, LaunchArgs.NoDaemon),
// Start, Args (only without a wrapper), then the role's args.
type Kind struct {
	// Start: extra args always appended.
	Start []string `toml:"start"`
	// Args: appended only when the command is not a wrapper (wrapper
	// "false", or "auto" found a plain binary); the old [codex]/[claude] args.
	Args []string `toml:"args"`
	// NoDaemon: args that keep a session off the CLI's shared background
	// server, passed to every launch and resume, a wrapper's too, when the
	// installed CLI takes them: its help lists their first arg, the flag
	// (NoDaemonFlag; agents.Manager.NoDaemon reads `<kind> --help`, and
	// `<kind> <subcommand> --help` for a Resume through a subcommand). A
	// line whose Resume, Start, Args (without a wrapper) or role args carry
	// them already gets them once. Once a daemon reads a launch whose pane
	// error names the flag, its later launches go without them until the
	// help reads differently or it restarts (agents.Manager.NoDaemon); the
	// ones it made before carried them. codex: ["--no-daemon"]. Empty = never.
	NoDaemon []string `toml:"no_daemon"`
	// Resume: args that resume session {session}, e.g. ["resume", "{session}"].
	Resume []string `toml:"resume"`
	// Model: args that select model {model}; empty = the kind cannot pick a
	// model (a role setting model, or DefaultModel, is then invalid).
	Model []string `toml:"model"`
	// DefaultModel: the model of the kind's roles that set none, passed
	// through Model (e.g. "gpt-6.1-sol" for codex); "" = the CLI's own
	// default.
	DefaultModel string `toml:"default_model"`
	// Effort: args that set reasoning effort {effort}; empty = the effort
	// reaches prompts only (Role.Effort is a template variable either way).
	Effort []string `toml:"effort"`
	// Spend: the spend level of the kind's roles (those whose
	// Role.AgentKind is the kind, a shell role's tool counting), in place
	// of [pipeline] spend: its notch mapping and its [spend.<level>] table
	// apply to them (Config.SpendLevel, applySpend). A built-in level or
	// one a [spend.<level>] table declares; "" = [pipeline] spend.
	Spend string `toml:"spend"`
	// Subagents: args that cap the subagents a session may have open at
	// once to {subagents} (Role.MaxSubagents, 1 or more), e.g. codex's
	// ["-c", "agents.max_concurrent_threads_per_session={subagents}"];
	// NoSubagents: args that turn subagents off (max_subagents = 0). Empty =
	// the kind cannot cap them, and the role key is ignored.
	Subagents   []string `toml:"subagents"`
	NoSubagents []string `toml:"no_subagents"`
	// MCPOff: keep the user's MCP servers out of every session of the kind
	// (see MCPOffArgs; codex and claude: true), through MCPStrict, which
	// turns servers off whatever their names, and MCPDisable, which turns
	// off each server a session would load from the Codex config
	// ([mcp_servers.<name>] tables not set enabled = false) except those in
	// MCPAllow: Codex merges -c tables into its config, so servers go off
	// only one by one, by name. A kind with neither ignores it.
	MCPOff   bool     `toml:"mcp_off"`
	MCPAllow []string `toml:"mcp_allow"`
	// PluginDisable: args that turn off plugin {plugin} (name@marketplace),
	// passed once per plugin under MCPOff, e.g. codex's ["-c",
	// "plugins.{plugin}.enabled=false"]: a Codex plugin's MCP servers (a
	// browser, a docs or GitHub server) are no [mcp_servers] table, so
	// MCPDisable does not reach them. PluginAllow are the plugins left on.
	PluginDisable []string `toml:"plugin_disable"`
	PluginAllow   []string `toml:"plugin_allow"`
	// MCPStrict: args passed once under MCPOff that keep MCP servers out of
	// a session whatever their names: claude's ["--strict-mcp-config"]
	// (Claude Code 2.1.292 then loads only the servers of --mcp-config:
	// none of the user, local, project or plugin servers, nor claude.ai
	// connectors), codex's ["-c", "features.apps=false"] (Codex 0.160's
	// built-in apps connector, the codex_apps server of ChatGPT's
	// connectors, which no [mcp_servers] table declares), and with it
	// ["-c", "skills.include_instructions=false"], which keeps the user's
	// skills list out of every turn (the judge reads the skill its prompt
	// links). MCPAllow does not apply; args naming a file of servers to
	// keep ("--mcp-config", "<path>") go in this list.
	MCPStrict []string `toml:"mcp_strict"`
	// MCPDisable: args that turn off MCP server {server}, passed once per
	// server, e.g. codex's ["-c", "mcp_servers.{server}.enabled=false"].
	MCPDisable []string `toml:"mcp_disable"`
	// MCPDisableURL, MCPDisableCommand: args that give MCP server {server} a
	// transport of the stated kind with a fixed value, passed once before its
	// MCPDisable for a server only the checkout's config declares (project_mcp
	// "off"; ProjectServer.Transport), e.g. codex's
	// ["-c", "mcp_servers.{server}.url=\"https://mcp.invalid\""] for a table with
	// a url and ["-c", "mcp_servers.{server}.command=\"true\""] for one with a
	// command. Codex 0.166 reads the tables of the session's -c flags before it
	// merges the checkout's, so enabled=false alone makes a table with no
	// transport and Codex stops at its start. The value is never the file's:
	// the PR controls it. Empty = no transport is passed for that kind of
	// table (claude and a custom kind have none).
	MCPDisableURL     []string `toml:"mcp_disable_url"`
	MCPDisableCommand []string `toml:"mcp_disable_command"`
	// ProjectMCP: the MCP servers the checkout's own .codex/config.toml
	// declares when the PR leaves .codex/ as its merge base has it (the
	// team's servers): "off" (the codex kind's default) turns each off
	// through MCPDisable like the user's, except those in MCPAllow, a server
	// the user's config does not declare first getting a transport
	// (MCPDisableURL, MCPDisableCommand; see ConfigOffArgs); "allow" (the
	// other kinds' default, "" counting as it) keeps them. A PR that changes
	// .codex/ loads none of them (ProjectUntrust).
	ProjectMCP string `toml:"project_mcp"`
	// ProjectUntrust: args that keep the checkout's own project
	// configuration out of one session, passed when the PR changes it
	// against its merge base (the paths the agents package knows for the
	// kind: codex .codex/, AGENTS.md and AGENTS.override.md; claude
	// .claude/, .mcp.json, and CLAUDE.md, CLAUDE.local.md and AGENTS.md in
	// any directory); {projects}, when present, is a TOML inline table
	// marking each of the checkout's paths untrusted (UntrustArgs). codex:
	// ["-c", "projects={projects}"], so the session treats the checkout as
	// an untrusted folder and loads nothing from its .codex/ (config, MCP
	// servers, hooks, rules) nor its AGENTS.md; claude:
	// ["--setting-sources", "user"], so it loads the user's settings only
	// (no project or local settings with their hooks, no .mcp.json servers,
	// skills, commands, agents, CLAUDE.md or AGENTS.md of the checkout).
	// Empty = such a session loads the PR's project config like any trusted
	// project's (ProjectDocsOff does not apply either).
	ProjectUntrust []string `toml:"project_untrust"`
	// ProjectDocsOff: args that keep only the checkout's instruction files
	// out of one session, passed instead of ProjectUntrust when they are
	// all the PR changes of the kind's project config, so the rest of it,
	// the team's, still loads. codex: ["-c", "project_doc_max_bytes=0"]:
	// Codex 0.160 then reads no AGENTS.md or AGENTS.override.md of the
	// project (core/src/agents_md.rs) and keeps its global AGENTS.md, and a
	// -c flag outranks the checkout's .codex/config.toml (session flags
	// over the project layer, config/src/config_layer_source.rs). Empty =
	// ProjectUntrust covers them (claude: --setting-sources user keeps its
	// CLAUDE.md and AGENTS.md out with the rest).
	ProjectDocsOff []string `toml:"project_docs_off"`
	// ToolOutputLimit: the most tokens of one tool call's output the CLI
	// keeps for the model, passed through ToolOutput (ToolOutputArgs) to
	// every launch and resume, and to the line of a shell role whose tool
	// is the kind; 0 = the CLI's own. codex: DefaultCodexToolOutputLimit.
	// A ceiling, not the size of a read: Codex 0.162.1 still cuts a
	// command's output at the 10,000 tokens its exec tool asks for by
	// default, so the roles read the repository notes in parts.
	ToolOutputLimit int `toml:"tool_output_limit"`
	// ToolOutput: args that set ToolOutputLimit {limit}, e.g. codex's
	// ["-c", "tool_output_token_limit={limit}"]; empty = the kind cannot
	// set it, and tool_output_limit is ignored.
	ToolOutput []string `toml:"tool_output"`
	// FullAccess: args that run the CLI's commands without its sandbox and
	// give it FullAccessRules, {rules} as a TOML basic string
	// (FullAccessArgs). Only the line of a shell role whose tool is the kind
	// gets them, as .FullAccess, where its command names it: codex-review's
	// passes them after its effort, so its args still win. codex:
	// ["-c", `sandbox_mode="danger-full-access"`, "-c",
	// "developer_instructions={rules}"]. Empty = the line passes none, and
	// the CLI's own config decides its sandbox.
	FullAccess []string `toml:"full_access"`
	// FullAccessRules: the text {rules} stands for in FullAccess, the rules
	// of a review that runs outside the CLI's sandbox, magnum's own words
	// and never a PR's. codex: CodexReviewRules.
	FullAccessRules string `toml:"full_access_rules"`
	// Name: args that name the session {title} at launch (claude --name).
	Name []string `toml:"name"`
	// Rename: a slash command typed while the agent works to (re)name its
	// session, e.g. "/rename {title}" (Codex has no name flag); "" = none.
	Rename string `toml:"rename"`
	// LoginCheck: a read-only command proving the CLI is logged in, split on
	// spaces (no shell, no quoting), e.g. "codex login status"; "" = none.
	LoginCheck string `toml:"login_check"`
	// LoginOK: how LoginCheck's output reads as logged in (see LoggedIn):
	// "text:<substring>", "regex:<expr>", "json:<dotted.path>" (a boolean in
	// the first JSON object of stdout) or "" (exit status 0).
	LoginOK string `toml:"login_ok"`
	// LoginFile: the CLI's login file, a relative path under the kind's
	// home (codex: CODEX_HOME, else ~/.codex); "" = none. A login pause
	// that a run proved (a reviewer's run or the judge's pane showed the
	// login error) holds until LoginCheck passes and this file changes,
	// because a check that reads the saved tokens says logged in while a
	// revoked refresh token fails every call (agents.Manager.LoginStamp).
	LoginFile string `toml:"login_file"`
	// Wrapper: "auto" (default), "true", "false" or "bypass" (see
	// WrapperAuto, WrapperBypass).
	Wrapper string `toml:"wrapper"`
	// Env: extra environment for the kind's panes (a role's env wins).
	Env map[string]string `toml:"env"`
	// HealthPatterns classify the pane's output (the trust-dialog, approval
	// and stalled patterns stay built in).
	HealthPatterns HealthPatterns `toml:"health_patterns"`
	// SessionSource: "herdr" (default) or "none" (see SessionHerdr).
	SessionSource string `toml:"session_source"`
	// OnPermissionPrompt: what magnum does when the agent stops at a
	// permission (approval) prompt during one of magnum's runs: "deny"
	// (default) answers No, "wait" leaves it for the human (see
	// PermissionDeny). The first-launch folder-trust dialog is handled
	// separately either way.
	OnPermissionPrompt string `toml:"on_permission_prompt"`
	// OnHooksReview: how magnum answers Codex's startup hooks review (hooks
	// new or changed since Codex last trusted them): "trust_own" (default)
	// trusts them when the checkout declares no hooks of its own, so all are
	// the user's, and declines them otherwise; "decline" always declines
	// (see HooksTrustOwn). Only a kind whose CLI shows that dialog uses it.
	OnHooksReview string `toml:"on_hooks_review"`
	// AfterDenyPrompt: the message sent (once per denied prompt, through
	// herdr agent.prompt, within the same run) when an agent whose
	// permission prompt magnum denied stops its turn and goes idle, so it
	// finishes the task without the command (Claude Code ends its turn on a
	// No). Default DefaultAfterDenyPrompt; "" sends nothing.
	AfterDenyPrompt string `toml:"after_deny_prompt"`
	// SwitchModel: the slash command typed into an idle agent's pane to
	// switch its session to model {model} (claude: "/model {model}"); "" =
	// the kind cannot switch in-session, so a per-model limit (health
	// pattern model_limit) pauses the kind like a usage limit.
	SwitchModel string `toml:"switch_model"`
	// FallbackModels: the models a session switches to, in order, when its
	// model hits a per-model limit (claude: ["opus", "sonnet"]); unused
	// without SwitchModel, so switch_model = "" alone turns switching off.
	// Empty = no fallback.
	FallbackModels []string `toml:"fallback_models"`
	// ResetModel: the SwitchModel argument that returns a session to the
	// CLI's own default model once the limit is over, for a role (and kind)
	// without a model (claude: "default"); "" = such a session stays on its
	// fallback.
	ResetModel string `toml:"reset_model"`
	// ExitKeys: the keys a hard quit sends, as herdr's pane send-keys takes
	// them (key combos: a printable key, "enter", "esc", "ctrl+d"), when
	// the agent is still the pane's foreground process two ctrl+c after
	// magnum asked it to quit and its screen shows no dialog (on Rex and
	// herdr-core only while that process, the agent its own hooks recorded
	// where they did, still leads the pane, as do the two ctrl+c then; a
	// dialog, an unreadable screen or another leader gets no key and no
	// close);
	// the pane is closed alone when it is still not an idle shell after
	// them (agents.Manager.ParkHard). The idle
	// park's early park (agents.Manager.ParkSessions) and the quit of one
	// session (agents.Manager.Quit) send them a second after one ctrl+c,
	// only when the pane shows the session's own conversation idle (herdr's
	// agent_session; on Rex and herdr-core the agent's own hooks from the
	// pane, its process still the foreground, which leads it again right
	// before each key) and its screen a bare prompt and no dialog, and
	// close nothing they leave running. claude: "/exit" then enter, one key
	// each (send-keys takes no word). Empty = the hard quit goes straight to
	// the close, and the early park and Quit send two ctrl+c.
	ExitKeys []string `toml:"exit_keys"`
	// StopAgentsKeys: the keys that stop the background agents of an agent
	// whose turn was interrupted, pressed in one call while it still reports
	// working 3 s after esc (agents' Tell through herdrshim's StopNote, on a
	// backend that types only at rest, herdr-core): Claude Code reports
	// working as long as its background agents run, so the note that asks to
	// stop them could never be typed. claude: its own shortcut "ctrl+x ctrl+k", twice, since
	// it asks for a second press within 3 s; it leaves background commands
	// alone, which do not keep it at work. Control keys and esc alone, never
	// one a dialog reads as an answer (StopKey), and of the kind claude
	// alone, whose transcript shows magnum whose turn it is. Empty = none is
	// pressed.
	StopAgentsKeys []string `toml:"stop_agents_keys"`
	// ContextPattern reads how full a session's context is from its pane's
	// status lines (agents.Manager.ContextUsed): a Go regexp with a capture
	// group named "used" (the percent of the context used) or "left" (the
	// percent left, read as 100 minus it), or both in alternatives; the
	// newest match counts. claude: DefaultClaudeContextPattern, which reads
	// a status line's "418k/1m (41%)" and Claude Code's own "Context left
	// until auto-compact: 8%". "" = the kind's panes show no figure, so
	// [pipeline] fix_compact_at never compacts its fixer.
	ContextPattern string `toml:"context_pattern"`
}

// StopKey reports whether key may stand in Kind.StopAgentsKeys: esc, or
// ctrl+<a-z> but for ctrl+m and ctrl+j, which are enter to a terminal. They
// are pressed with no look at the screen between them, so a key that a
// dialog reads as an answer (enter, a letter, a number) is none.
func StopKey(key string) bool {
	if key == "esc" {
		return true
	}
	return strings.HasPrefix(key, "ctrl+") && terminal.ValidKey(terminal.Key(key)) && key != "ctrl+m" && key != "ctrl+j"
}

// DefaultClaudeContextPattern is the claude kind's context_pattern: a
// percent in parentheses, as a status line shows the context used
// ("418k/1m (41%)"), or Claude Code's warning as the context fills up
// ("Context left until auto-compact: 8%").
const DefaultClaudeContextPattern = `(?:\((?P<used>\d{1,3})%\)|Context left until auto-compact: (?P<left>\d{1,3})%)`

// Capture groups of Kind.ContextPattern.
const (
	ContextUsedGroup = "used" // the percent of the context used
	ContextLeftGroup = "left" // the percent left
)

// ContextRegexp compiles ContextPattern: nil without one, an error naming
// the key for a pattern that does not compile or names neither capture
// group (ContextUsedGroup, ContextLeftGroup).
func (k Kind) ContextRegexp() (*regexp.Regexp, error) {
	if k.ContextPattern == "" {
		return nil, nil
	}
	re, err := regexp.Compile(k.ContextPattern)
	if err != nil {
		return nil, fmt.Errorf("context_pattern %q: %w", k.ContextPattern, err)
	}
	if names := re.SubexpNames(); !slices.Contains(names, ContextUsedGroup) && !slices.Contains(names, ContextLeftGroup) {
		return nil, fmt.Errorf("context_pattern %q names neither a (?P<%s>...) nor a (?P<%s>...) group", k.ContextPattern, ContextUsedGroup, ContextLeftGroup)
	}
	return re, nil
}

// RoleModel is the model a role's sessions are configured to run: the
// role's own model, else its kind's default_model ("" = the CLI's default;
// a shell role: its own model only).
func (c *Config) RoleModel(r Role) string {
	if r.Model != "" || r.IsShell() {
		return r.Model
	}
	k, _ := c.KindSpec(r.Kind)
	return k.DefaultModel
}

// SwitchModelCommand is SwitchModel with {model} replaced ("" when the kind
// cannot switch or model is empty).
func (k Kind) SwitchModelCommand(model string) string {
	if k.SwitchModel == "" || model == "" {
		return ""
	}
	return strings.ReplaceAll(k.SwitchModel, PlaceholderModel, model)
}

// DefaultAfterDenyPrompt is every built-in and declared kind's
// after_deny_prompt.
const DefaultAfterDenyPrompt = "magnum denied that command: review roles never run approval-gated or destructive commands. " +
	"Continue the task without it and finish as instructed."

// Kind.OnPermissionPrompt values.
const (
	// PermissionDeny: answer the prompt's No option, once per prompt and at
	// most a bounded number of times per run, so a review agent that hits a
	// prompt its CLI shows even in its no-approval mode (Claude Code's
	// "Dangerous rm operation" check) carries on instead of stalling the round.
	PermissionDeny = "deny"
	// PermissionWait: never answer; the agent stays blocked until the human
	// answers or the round times out.
	PermissionWait = "wait"
)

// Kind.OnHooksReview values.
const (
	// HooksTrustOwn: pick "Trust all and continue" when the checkout carries
	// no hooks of its own (no .codex/hooks.json, no hooks or plugins in its
	// .codex/config.toml), so every hook listed comes from the user's Codex
	// home or an installed plugin; "Continue without trusting" otherwise.
	HooksTrustOwn = "trust_own"
	// HooksDecline: always "Continue without trusting": the session runs
	// without the untrusted hooks until the user trusts them in their own
	// Codex.
	HooksDecline = "decline"
)

// ProjectServer is an MCP server the checkout's Codex config declares
// (LaunchArgs.ProjectServers), turned off under project_mcp "off".
type ProjectServer struct {
	// Name is the server's name, a TOML bare key.
	Name string
	// Transport is the kind of table the server has, MCPTransportURL or
	// MCPTransportCommand, when the user's config does not declare a server
	// of that name: its override then carries a transport of that kind
	// (MCPDisableURL, MCPDisableCommand), since no table of the user's holds
	// one. Empty = the override is MCPDisable alone: the user's config
	// declares the server too, and its table carries the transport.
	Transport string
}

// ProjectServer.Transport values: the key of the server's table that tells
// how Codex reaches it.
const (
	MCPTransportURL     = "url"
	MCPTransportCommand = "command"
)

// Kind.ProjectMCP values.
const (
	// ProjectMCPAllow: the MCP servers of an unchanged .codex/config.toml
	// in the checkout (the base branch's, so the team's) load.
	ProjectMCPAllow = "allow"
	// ProjectMCPOff: they are turned off like the user's (MCPDisable),
	// except those in MCPAllow.
	ProjectMCPOff = "off"
)

// HealthPatterns are regular expressions (RE2, matched case-insensitively)
// that classify an agent pane's recent output. Setting one list replaces
// that list only.
//
// ModelLimit patterns name a cap on one model while the account still has
// usage left ("You've reached your Fable limit"). They are checked before
// UsageLimit; a named group "model" captures the model, else the session's
// current model is the limited one.
//
// Refused patterns name a safety warning of the agent's provider about the
// content (Codex's "flagged for possible cybersecurity risk"): the round
// ends at once and the PR is never reviewed again (a provider may block an
// account it takes for an abuser), so they are checked first.
type HealthPatterns struct {
	Refused       []string `toml:"refused"`        // end the round and flag the PR: never reviewed again
	LoginRequired []string `toml:"login_required"` // pause the kind until the human logs in
	ModelLimit    []string `toml:"model_limit"`    // switch the session to a fallback model (see Kind.FallbackModels)
	UsageLimit    []string `toml:"usage_limit"`    // pause until the reset time the text names
	Overloaded    []string `toml:"overloaded"`     // retry with backoff
}

// HealthRegexps are compiled HealthPatterns.
type HealthRegexps struct {
	Refused, LoginRequired, ModelLimit, UsageLimit, Overloaded []*regexp.Regexp
}

// Compile compiles every pattern with the (?i) flag.
func (h HealthPatterns) Compile() (HealthRegexps, error) {
	var out HealthRegexps
	var errs []error
	compile := func(list string, exprs []string) []*regexp.Regexp {
		res := make([]*regexp.Regexp, 0, len(exprs))
		for _, e := range exprs {
			re, err := regexp.Compile(`(?i)` + e)
			if err != nil {
				errs = append(errs, fmt.Errorf("health_patterns.%s %q: %w", list, e, err))
				continue
			}
			res = append(res, re)
		}
		return res
	}
	out.Refused = compile("refused", h.Refused)
	out.LoginRequired = compile("login_required", h.LoginRequired)
	out.ModelLimit = compile("model_limit", h.ModelLimit)
	out.UsageLimit = compile("usage_limit", h.UsageLimit)
	out.Overloaded = compile("overloaded", h.Overloaded)
	return out, errors.Join(errs...)
}

// DefaultHealthPatterns returns the classifier patterns magnum has always
// used for Codex and Claude (a fresh copy); every kind starts from them.
func DefaultHealthPatterns() HealthPatterns {
	return HealthPatterns{
		// Codex's safety warnings: its cybersecurity refusal ("This content
		// was flagged for possible cybersecurity risk. ... more cyber
		// permissive safeguards, apply for Daybreak access ..."), whose
		// words count anywhere (a wrapped line too), and the policy forms
		// (a usage policy violation, abuse, a threat) only in Codex's own
		// error (■, ERROR:) and warning (⚠, WARNING:) lines, so a review
		// that writes about abuse or a threat in the code is none.
		Refused: []string{
			`flagged\s+for\s+possible\s+cyber\s*security\s+risk`,
			`cyber\s+permissive\s+safeguards`,
			`\bdaybreak\s+access\b`,
			`(?m)^[ \t]*(?:■|⚠|(?-i:ERROR|WARNING):)[^\n]*(?:violat[^\n]*usage\s+polic|\babus(?:e|ive)\b|\bthreats?\b)`,
		},
		LoginRequired: []string{
			`\bnot logged in\b`,
			`please run /login`,
			`\bcodex login\b`,
			`\bclaude (?:auth )?login\b`,
			`invalid api key`,
			`oauth token (?:has )?expired`,
			`authentication_error`,
			`api error:? 401\b`,
			`\b401 unauthori[sz]ed`,
			`\bstatus:? 401\b`,
			`access token could not be refreshed`,
			`refresh token (?:was already used|has expired|is invalid|expired)`,
			`\bsign in again\b`,
			`sign in with chatgpt`,
			`select login method`,
			`\btoken_expired\b`,
		},
		// A model's own cap: Claude Code's "You've reached your Fable
		// limit. /model to switch models." and "You've hit your Opus limit ·
		// resets 3:45pm" (the account windows still have room). The last is
		// Claude Code's consent before it bills Fable to usage credits once
		// the plan's share of Fable is used ("Fable limit reached ·
		// continuing on Fable 5.1 uses usage credits"): magnum never consents
		// to a bill, so the session moves on to a fallback model.
		ModelLimit: []string{
			`you(?:'|’|‘)?ve (?:reached|hit) your (?P<model>fable|mythos|opus|sonnet|haiku)\b[\w .-]* limit`,
			`(?P<model>fable|mythos|opus|sonnet|haiku)\b[\w .-]* limit reached`,
			`/model to switch models`,
			`continuing on (?P<model>fable)\b[\w .-]*\busage credits`,
		},
		// Account-wide limits only: the optional word is never a model name
		// (those are model_limit above).
		UsageLimit: []string{
			`you(?:'|’|‘)?ve hit your (?:(?:usage|session|weekly|daily|monthly|5-hour|account|plan) )?limit`,
			`you(?:'|’|‘)?ve reached your (?:(?:usage|session|weekly|daily|monthly|5-hour|account|plan) )?limit`,
			`\busage limit reached`,
			`\b(?:5-hour|weekly|session|daily) limit reached`,
			`you(?:'|’|‘)?re out of (?:extra )?usage`,
			`\bquota exceeded\b`,
			`\binsufficient_quota\b`,
		},
		Overloaded: []string{
			`overloaded_error`,
			`api error:? (?:5\d\d|429)\b`,
			`api error \((?:request timed out|connection error)`,
			`\bstatus:? (?:5\d\d|429)\b`,
			`\b429 too many requests\b`,
			`\brate limit exceeded\b`,
			`\brate_limit_error\b`,
			`stream disconnected before completion`,
			`\breconnecting\b`,
			`retrying in \d+(?:\.\d+)?\s*(?:s|sec|secs|seconds?)\b`,
			`\bhigh demand\b`,
			`\b(?:service unavailable|internal server error|bad gateway|gateway timeout)\b`,
			`\b(?:server|servers|api|model|service) (?:is |are )?(?:currently )?overloaded\b`,
			`(?m)^[^\w\n]*overloaded\b`,
			`\brequest timed out\b`,
			// Codex ends a turn at once with "failed to load workspace
			// requirements" (codex_error_info "other"), a passing fault:
			// the round continues as after an overload.
			`\bfailed to load workspace requirements\b`,
		},
	}
}

// DefaultKinds returns the built-in kinds (fresh copies):
//
//   - codex (0.160): args ["--dangerously-bypass-approvals-and-sandbox"],
//     resume ["resume","{session}"], model ["--model","{model}"],
//     effort ["-c","model_reasoning_effort={effort}"], rename "/rename {title}",
//     login_check "codex login status" + login_ok "text:Logged in",
//     mcp_off true with mcp_strict ["-c","features.apps=false",
//     "-c","skills.include_instructions=false"] and
//     mcp_disable ["-c","mcp_servers.{server}.enabled=false"],
//     project_untrust ["-c","projects={projects}"], project_docs_off
//     ["-c","project_doc_max_bytes=0"], project_mcp "off", tool_output_limit
//     65536 with tool_output ["-c","tool_output_token_limit={limit}"],
//     full_access ["-c",`sandbox_mode="danger-full-access"`,
//     "-c","developer_instructions={rules}"] with full_access_rules
//     CodexReviewRules (codex-review's line only),
//     no_daemon ["--no-daemon"] (when `codex --help` and `codex resume
//     --help` list it: Codex 0.173.0 does).
//   - claude: args ["--dangerously-skip-permissions"],
//     resume ["--resume","{session}"], model ["--model","{model}"],
//     effort ["--effort","{effort}"], name ["--name","{title}"], login_check
//     "claude auth status" + login_ok "json:loggedIn", switch_model
//     "/model {model}", fallback_models ["opus","sonnet"], reset_model
//     "default", project_untrust ["--setting-sources","user"], mcp_off true
//     with mcp_strict ["--strict-mcp-config"], exit_keys ["/","e","x","i",
//     "t","enter"], stop_agents_keys ["ctrl+x","ctrl+k","ctrl+x","ctrl+k"],
//     context_pattern DefaultClaudeContextPattern.
//   - droid (0.232): resume ["--resume","{session}"]; no model, effort or
//     name flag in interactive mode, no login check.
//   - omp (18.4): resume ["--resume={session}"], model ["--model={model}"],
//     effort ["--thinking={effort}"]; no login check.
//
// All use wrapper "auto", session_source "herdr", on_permission_prompt
// "deny", on_hooks_review "trust_own", project_mcp "allow" (codex: "off"),
// DefaultAfterDenyPrompt and DefaultHealthPatterns. The codex and
// claude args make a plain binary run without approval prompts and (codex)
// without its sandbox, as the user's zsh wrappers do: review agents run
// tests and `gh`, and magnum answers every approval prompt No. Args apply
// only without a wrapper, so a wrapper's own flags are never doubled.
func DefaultKinds() map[string]Kind {
	base := func(k Kind) Kind {
		k.Wrapper, k.SessionSource, k.HealthPatterns = WrapperAuto, SessionHerdr, DefaultHealthPatterns()
		k.OnPermissionPrompt, k.AfterDenyPrompt, k.OnHooksReview = PermissionDeny, DefaultAfterDenyPrompt, HooksTrustOwn
		k.ProjectMCP = cmp.Or(k.ProjectMCP, ProjectMCPAllow)
		return k
	}
	return map[string]Kind{
		KindCodex: base(Kind{
			Args: []string{"--dangerously-bypass-approvals-and-sandbox"},
			// The team's project MCP servers got no call in 307 review
			// sessions, and each one is outside code in a session that
			// reads untrusted PR content (DECISIONS "Four built-in
			// defaults follow what the operator chose by hand"): off,
			// mcp_allow keeping one by name.
			ProjectMCP: ProjectMCPOff,
			// Codex 0.162 resumes a session from a directory other than the
			// one it recorded only after a "Working directory · resume"
			// dialog (tui.resume_cwd: current | session), which magnum does
			// not answer: a parked session restored into another slot takes
			// the slot's directory.
			Resume:     []string{"resume", PlaceholderSession, "-c", "tui.resume_cwd=current"},
			Model:      []string{"--model", PlaceholderModel},
			Effort:     []string{"-c", "model_reasoning_effort=" + PlaceholderEffort},
			Rename:     "/rename " + PlaceholderTitle,
			LoginCheck: "codex login status", LoginOK: "text:Logged in", LoginFile: "auth.json",
			// The spawned-agent threads open at once, the primary excluded
			// (at least 1); agents.enabled = false removes the tools.
			Subagents: []string{"-c", "agents.max_concurrent_threads_per_session=" + PlaceholderSubagents}, NoSubagents: []string{"-c", "agents.enabled=false"},
			// Codex 0.160's built-in apps connector (the codex_apps MCP
			// server, ChatGPT's connectors) is declared by no
			// [mcp_servers] table: the stable "apps" feature (on by
			// default; `codex features list`) turns it off as a whole.
			// skills.include_instructions (a boolean of Codex's config
			// schema: "whether turns receive the automatic skills
			// instructions block") keeps the user's skills list, about 5,900
			// tokens in every judge request, out of the session.
			MCPOff: true, MCPStrict: []string{"-c", "features.apps=false", "-c", "skills.include_instructions=false"},
			MCPDisable: []string{"-c", "mcp_servers." + PlaceholderServer + ".enabled=false"},
			// Codex 0.166 reads a -c table before it merges the project's (a
			// trusted checkout's .codex/config.toml): enabled=false alone
			// makes a table with no transport for a server only the project
			// declares, and Codex stops at its start ("failed to load
			// workspace requirements: invalid data"). With a url of the
			// table's kind, 0.162.1 and 0.166.0 both start and list the
			// server as disabled (the command form is the same shape, but
			// no run has shown it yet). The values are fixed: nothing of
			// the PR's file reaches the line.
			MCPDisableURL:     []string{"-c", "mcp_servers." + PlaceholderServer + `.url="https://mcp.invalid"`},
			MCPDisableCommand: []string{"-c", "mcp_servers." + PlaceholderServer + `.command="true"`},
			// Codex 0.162 reads a plugin's enabled flag from its
			// [plugins."name@marketplace"] table, which a dotted -c path
			// reaches (a quoted key in the path does not); a plugin's MCP
			// servers (the playwright plugin's browser, for one) load with
			// the plugin, outside every [mcp_servers] table.
			PluginDisable: []string{"-c", "plugins." + PlaceholderPlugin + ".enabled=false"},
			// Codex 0.160 merges a -c table into the user's config
			// (config/src/overrides.rs, merge.rs) and decides a folder's
			// trust from those session flags before the project layers load
			// (config/src/loader/mod.rs), so the table overrides the trust
			// magnum recorded for one session only.
			ProjectUntrust: []string{"-c", "projects=" + PlaceholderProjects},
			// Codex 0.160 loads the project's AGENTS.md (AGENTS.override.md
			// first) from the root to the session's cwd only when
			// project_doc_max_bytes is above 0 (core/src/agents_md.rs).
			ProjectDocsOff: []string{"-c", "project_doc_max_bytes=0"},
			// Codex 0.162.1 replaces its truncation policy for every tool
			// output it keeps with tool_output_token_limit
			// (models-manager/src/model_info.rs); its exec tool still asks
			// for 10,000 tokens by default (core/src/tools/context.rs), so
			// this is the ceiling of the reads a model asks to make larger.
			ToolOutputLimit: DefaultCodexToolOutputLimit,
			ToolOutput:      []string{"-c", "tool_output_token_limit=" + PlaceholderLimit},
			// Codex 0.174 reads each -c value as TOML, and the highest
			// config layer that names sandbox_mode decides: the -c layer
			// ranks above the user's and a project's. `codex review` takes no
			// --sandbox flag after the subcommand, and a root flag would beat
			// every layer, the role's args too. Its review sub-agent keeps the
			// sandbox and the developer instructions, with approvals at never
			// (DECISIONS "codex-review runs without Codex's sandbox").
			FullAccess:      []string{"-c", `sandbox_mode="danger-full-access"`, "-c", "developer_instructions=" + PlaceholderRules},
			FullAccessRules: CodexReviewRules,
			// Codex 0.173.0 attaches an interactive launch to one shared
			// app-server daemon per CODEX_HOME (and starts it), unless the
			// line carries --no-daemon, --search or a -c other than
			// features.<name>=<bool> (codex-rs tui/src/daemon_startup.rs);
			// the daemon runs every client's commands with the environment
			// it started with, so a pane's identity, TMPDIR and hook socket
			// would be another terminal's. The flag came with
			// openai/codex#46088 (merged 2026-09-17); an older Codex refuses
			// it, so it goes only where the help lists it.
			NoDaemon: []string{"--no-daemon"},
		}),
		KindClaude: base(Kind{
			Args:       []string{"--dangerously-skip-permissions"},
			Resume:     []string{"--resume", PlaceholderSession},
			Model:      []string{"--model", PlaceholderModel},
			Effort:     []string{"--effort", PlaceholderEffort},
			Name:       []string{"--name", PlaceholderTitle},
			LoginCheck: "claude auth status", LoginOK: "json:loggedIn",
			SwitchModel: "/model " + PlaceholderModel, FallbackModels: []string{"opus", "sonnet"}, ResetModel: "default",
			DefaultModel: "opus", // never the default of the account the machine has
			// Claude Code loads the checkout's .claude/settings.json (hooks,
			// env, plugins), .mcp.json, skills, commands, agents, the
			// CLAUDE.md of each directory and, where a project has no
			// CLAUDE.md, its AGENTS.md (2.1.292's built-in agents-md
			// plugin) through the "project" setting source, and
			// .claude/settings.local.json and CLAUDE.local.md through
			// "local": user alone keeps all of them out for one session
			// (code.claude.com/docs permissions "What runs before you trust
			// a folder", mcp "Project scope"), the operator's settings,
			// servers and CLAUDE.md kept.
			ProjectUntrust: []string{"--setting-sources", "user"},
			// --strict-mcp-config without --mcp-config: Claude Code 2.1.292
			// skips the loader of the user, local, project and plugin
			// servers and the claude.ai connectors (code.claude.com/docs
			// cli-reference "--strict-mcp-config"); it has no flag that
			// turns one server off.
			MCPOff: true, MCPStrict: []string{"--strict-mcp-config"},
			// Claude Code 2.1 exits on /exit; herdr's send-keys validates
			// every key before it writes any and takes no word, so the
			// command goes one key at a time.
			ExitKeys: []string{"/", "e", "x", "i", "t", "enter"},
			// chat:killAgents (code.claude.com/docs keybindings), probed on
			// Claude Code 2.1.358: esc ends the turn and leaves the background
			// agents running and the status at working; these keys stop them,
			// and Claude is at rest a few seconds later.
			StopAgentsKeys: []string{"ctrl+x", "ctrl+k", "ctrl+x", "ctrl+k"},
			ContextPattern: DefaultClaudeContextPattern,
			// Claude Code shows a dim next-prompt suggestion in the empty
			// composer after a turn (docs "Prompt suggestions"), which a
			// screen read cannot tell from a draft: the park's look found a
			// composer that was not bare and the idle agent stayed. No one
			// reads a suggestion in magnum's panes, and each costs a model
			// call; the variable outranks the setting.
			Env: map[string]string{"CLAUDE_CODE_ENABLE_PROMPT_SUGGESTION": "false"},
		}),
		KindDroid: base(Kind{Resume: []string{"--resume", PlaceholderSession}}),
		KindOMP: base(Kind{
			Resume: []string{"--resume=" + PlaceholderSession},
			Model:  []string{"--model=" + PlaceholderModel},
			Effort: []string{"--thinking=" + PlaceholderEffort},
		}),
	}
}

// LaunchArgs are the per-start values Kind.Argv substitutes.
type LaunchArgs struct {
	Session string   // session id to resume; "" = a fresh session (Resume is skipped)
	Title   string   // the pane title; "" skips Name
	Model   string   // Role.Model; "" = the kind's DefaultModel, and Model is skipped when that is "" too
	Effort  string   // Role.Effort; "" skips Effort
	Wrapper bool     // the command is a wrapper function (Args are skipped)
	Extra   []string // Role.Args, appended last as given

	// Subagents is Role.MaxSubagents: nil skips Subagents and NoSubagents,
	// 0 takes NoSubagents, more takes Subagents.
	Subagents *int
	// MCPServers are the MCP servers the session would load (the Codex
	// config's); MCPOffArgs turns them off. Plugins are the Codex plugins
	// the session would load (name@marketplace); PluginOffArgs turns them
	// off.
	MCPServers, Plugins []string
	// ProjectServers are the MCP servers the checkout's unchanged
	// .codex/config.toml declares, turned off under project_mcp "off";
	// Untrusted are the checkout's paths whose project config the session
	// must not load (the PR changes .codex/). See ConfigOffArgs.
	ProjectServers []ProjectServer
	Untrusted      []string
	// DocsOff: the session gets ProjectDocsOff (the PR changes only the
	// checkout's instruction files).
	DocsOff bool
	// NoDaemon: the installed CLI takes the kind's NoDaemon args
	// (agents.Manager.NoDaemon read its help), so the line gets them,
	// unless it carries them already.
	NoDaemon bool
}

// Argv builds the args after the command name (herdr shell-quotes each one):
// Resume, Name, Model (a.Model, else DefaultModel), Effort, Subagents (or
// NoSubagents for 0), ToolOutputArgs, ConfigOffArgs(a.MCPServers,
// a.ProjectServers, a.Untrusted, a.DocsOff), NoDaemon (a.NoDaemon, unless
// another group of the line carries it), Start, Args (no wrapper only), then
// a.Extra. A group whose value is empty is skipped;
// placeholders are replaced in every element. A session that is no
// SessionArgOK is skipped too: the launch goes without the resume rather
// than with an id the CLI could read as a flag.
func (k Kind) Argv(a LaunchArgs) []string {
	var out []string
	add := func(group []string, placeholder, value string) {
		if value == "" {
			return
		}
		for _, s := range group {
			out = append(out, strings.ReplaceAll(s, placeholder, value))
		}
	}
	if SessionArgOK(a.Session) {
		add(k.Resume, PlaceholderSession, a.Session)
	}
	add(k.Name, PlaceholderTitle, a.Title)
	add(k.Model, PlaceholderModel, cmp.Or(a.Model, k.DefaultModel))
	add(k.Effort, PlaceholderEffort, a.Effort)
	switch {
	case a.Subagents == nil:
	case *a.Subagents == 0:
		out = append(out, k.NoSubagents...)
	default:
		add(k.Subagents, PlaceholderSubagents, strconv.Itoa(*a.Subagents))
	}
	out = append(out, k.ToolOutputArgs()...)
	out = append(out, k.ConfigOffArgs(a.MCPServers, a.Plugins, a.ProjectServers, a.Untrusted, a.DocsOff)...)
	tail := slices.Clone(k.Start)
	if !a.Wrapper {
		tail = append(tail, k.Args...)
	}
	tail = append(tail, a.Extra...)
	if a.NoDaemon && len(k.NoDaemon) > 0 && !holdsRun(out, k.NoDaemon) && !holdsRun(tail, k.NoDaemon) {
		out = append(out, k.NoDaemon...)
	}
	return append(out, tail...)
}

// NoDaemonFlag is the first arg of NoDaemon, the flag the CLI's help must
// list for NoDaemon to be passed; "" when the kind has none.
func (k Kind) NoDaemonFlag() string {
	if len(k.NoDaemon) == 0 {
		return ""
	}
	return k.NoDaemon[0]
}

// holdsRun reports whether args hold run as consecutive elements.
func holdsRun(args, run []string) bool {
	for i := range args {
		if i+len(run) <= len(args) && slices.Equal(args[i:i+len(run)], run) {
			return true
		}
	}
	return false
}

// SessionArgOK reports whether a session id may go into a resume's args, a
// row or a file's name: 1 to 256 bytes of letters, digits and . _ : @ + =
// -, the first a letter or a digit (a leading "=" is zsh's EQUALS expansion
// in a pasted line). No "/", "\" or glob character: the readers name a
// transcript or a rollout by the id, which must not climb out of the
// agent's own directory nor match another session's file.
// An id an agent's hook planted (`--dangerously-skip-permissions`,
// `--settings=x.json`) would be read as a flag after `--resume` or as an
// option of `codex resume`, which takes the id as a positional argument and
// has no "=" form; such an id is never passed.
func SessionArgOK(id string) bool {
	if id == "" || len(id) > 256 || !alnum(id[0]) {
		return false
	}
	for i := range len(id) {
		switch c := id[i]; {
		case alnum(c), strings.IndexByte("._:@+=-", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// alnum reports whether c is an ASCII letter or digit.
func alnum(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' }

// DefaultCodexToolOutputLimit is the codex kind's tool_output_limit: about
// 256 KiB at Codex's four bytes a token, room for today's 97 KB notes and
// the reads a model asks to make larger.
const DefaultCodexToolOutputLimit = 65536

// ToolOutputArgs are ToolOutput with {limit} replaced by ToolOutputLimit;
// nil when the limit is 0 (the CLI's own) or the kind has no ToolOutput.
func (k Kind) ToolOutputArgs() []string {
	if k.ToolOutputLimit <= 0 || len(k.ToolOutput) == 0 {
		return nil
	}
	limit := strconv.Itoa(k.ToolOutputLimit)
	out := make([]string, len(k.ToolOutput))
	for i, a := range k.ToolOutput {
		out[i] = strings.ReplaceAll(a, PlaceholderLimit, limit)
	}
	return out
}

// FullAccessArgs are FullAccess with {rules} replaced by FullAccessRules as
// a TOML basic string (TOMLString), which a Codex -c value decodes to the
// text word for word; nil when the kind has no FullAccess.
func (k Kind) FullAccessArgs() []string {
	if len(k.FullAccess) == 0 {
		return nil
	}
	rules := TOMLString(k.FullAccessRules)
	out := make([]string, len(k.FullAccess))
	for i, a := range k.FullAccess {
		out[i] = strings.ReplaceAll(a, PlaceholderRules, rules)
	}
	return out
}

// MCPOffArgs are the args that keep the user's MCP servers out of a
// session: MCPStrict, then MCPDisable with {server} replaced, once per
// given server not in MCPAllow, in order; nil when MCPOff is false or the
// kind has neither.
func (k Kind) MCPOffArgs(servers []string) []string {
	if !k.MCPOff {
		return nil
	}
	out := slices.Clone(k.MCPStrict)
	if len(k.MCPDisable) == 0 {
		return out
	}
	for _, s := range servers {
		if slices.Contains(k.MCPAllow, s) {
			continue
		}
		for _, a := range k.MCPDisable {
			out = append(out, strings.ReplaceAll(a, PlaceholderServer, s))
		}
	}
	return out
}

// PluginOffArgs are the args that keep the user's plugins out of a
// session: PluginDisable with {plugin} replaced, once per given plugin not
// in PluginAllow, in order; nil when MCPOff is false or the kind has no
// PluginDisable.
func (k Kind) PluginOffArgs(plugins []string) []string {
	if !k.MCPOff || len(k.PluginDisable) == 0 {
		return nil
	}
	var out []string
	for _, p := range plugins {
		if slices.Contains(k.PluginAllow, p) {
			continue
		}
		for _, a := range k.PluginDisable {
			out = append(out, strings.ReplaceAll(a, PlaceholderPlugin, p))
		}
	}
	return out
}

// ConfigOffArgs are the args that keep configuration out of a session:
// MCPStrict under MCPOff, MCPDisable once per server to turn off (servers
// under MCPOff, then under ProjectMCP "off" each project server not among
// them; none in MCPAllow, nothing without MCPDisable), a project server with
// a Transport first getting that kind's MCPDisableURL or MCPDisableCommand,
// PluginDisable once per plugin (PluginOffArgs), then ProjectDocsOff when
// docsOff and UntrustArgs(untrusted).
func (k Kind) ConfigOffArgs(servers, plugins []string, project []ProjectServer, untrusted []string, docsOff bool) []string {
	out := k.MCPOffArgs(servers)
	out = append(out, k.PluginOffArgs(plugins)...)
	if k.ProjectMCP == ProjectMCPOff && len(k.MCPDisable) > 0 {
		for _, s := range project {
			if slices.Contains(k.MCPAllow, s.Name) || k.MCPOff && slices.Contains(servers, s.Name) {
				continue
			}
			var transport []string
			switch s.Transport {
			case MCPTransportURL:
				transport = k.MCPDisableURL
			case MCPTransportCommand:
				transport = k.MCPDisableCommand
			}
			for _, group := range [][]string{transport, k.MCPDisable} {
				for _, a := range group {
					out = append(out, strings.ReplaceAll(a, PlaceholderServer, s.Name))
				}
			}
		}
	}
	if docsOff {
		out = append(out, k.ProjectDocsOff...)
	}
	return append(out, k.UntrustArgs(untrusted)...)
}

// UntrustArgs are ProjectUntrust for a checkout at paths, with {projects},
// where an arg has it, replaced by one TOML inline table marking each path
// untrusted, e.g. {"/p/x"={trust_level="untrusted"}} (a second -c of the
// same key would replace the first); args without it (claude's
// --setting-sources user) as they are. nil without paths or
// ProjectUntrust.
func (k Kind) UntrustArgs(paths []string) []string {
	if len(paths) == 0 || len(k.ProjectUntrust) == 0 {
		return nil
	}
	entries := make([]string, len(paths))
	for i, p := range paths {
		entries[i] = TOMLString(p) + `={trust_level="untrusted"}`
	}
	table := "{" + strings.Join(entries, ",") + "}"
	out := make([]string, len(k.ProjectUntrust))
	for i, a := range k.ProjectUntrust {
		out[i] = strings.ReplaceAll(a, PlaceholderProjects, table)
	}
	return out
}

// TOMLString renders s as a TOML basic string.
func TOMLString(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for _, r := range s {
		switch {
		case r == '"' || r == '\\':
			b.WriteByte('\\')
			b.WriteRune(r)
		case r < 0x20 || r == 0x7f:
			fmt.Fprintf(&b, `\u%04X`, r)
		default:
			b.WriteRune(r)
		}
	}
	b.WriteByte('"')
	return b.String()
}

// RenameCommand is Rename with {title} replaced ("" when the kind has none).
func (k Kind) RenameCommand(title string) string {
	if k.Rename == "" {
		return ""
	}
	return strings.ReplaceAll(k.Rename, PlaceholderTitle, title)
}

// LoginArgv splits LoginCheck on spaces: the command name and its args
// (nil when the kind has no login check).
func (k Kind) LoginArgv() []string { return strings.Fields(k.LoginCheck) }

// LoggedIn reads LoginCheck's output per LoginOK. exitOK is whether the
// command exited 0. readable is false when the output could not be read
// (json: no JSON object in stdout, or the path is not a boolean); the caller
// then decides between "not logged in" and "the check could not run".
//
//	text:<s>   loggedIn = stdout+stderr contains s (case-sensitive)
//	regex:<re> loggedIn = stdout+stderr matches re
//	json:<p>   loggedIn = the boolean at dotted path p of stdout's first JSON object
//	""         loggedIn = exitOK
func (k Kind) LoggedIn(stdout, stderr string, exitOK bool) (loggedIn, readable bool) {
	mode, value, err := parseLoginOK(k.LoginOK)
	if err != nil {
		return false, false
	}
	both := stdout + "\n" + stderr
	switch mode {
	case "text":
		return strings.Contains(both, value), true
	case "regex":
		re, err := regexp.Compile(value)
		if err != nil {
			return false, false
		}
		return re.MatchString(both), true
	case "json":
		// Decode only the first object: whatever follows it (another object,
		// a stray brace in a trailing log line) is not part of the answer.
		i := strings.IndexByte(stdout, '{')
		if i < 0 {
			return false, false
		}
		var v any
		if json.NewDecoder(strings.NewReader(stdout[i:])).Decode(&v) != nil {
			return false, false
		}
		for key := range strings.SplitSeq(value, ".") {
			m, ok := v.(map[string]any)
			if !ok {
				return false, false
			}
			v = m[key]
		}
		b, ok := v.(bool)
		return b, ok
	}
	return exitOK, true
}

func parseLoginOK(s string) (mode, value string, err error) {
	if s == "" {
		return "", "", nil
	}
	mode, value, ok := strings.Cut(s, ":")
	if !ok || value == "" {
		return "", "", fmt.Errorf("login_ok %q: want text:<substring>, regex:<expr> or json:<path>", s)
	}
	switch mode {
	case "text", "json":
	case "regex":
		if _, err := regexp.Compile(value); err != nil {
			return "", "", fmt.Errorf("login_ok %q: %w", s, err)
		}
	default:
		return "", "", fmt.Errorf("login_ok %q: want text:<substring>, regex:<expr> or json:<path>", s)
	}
	return mode, value, nil
}

// KindSpec returns the merged [kinds.<name>] spec (user keys over
// DefaultKinds); false for "shell" and undeclared names.
func (c *Config) KindSpec(name string) (Kind, bool) {
	k, ok := c.kinds()[name]
	return k, ok
}

// KindNames lists the declared kinds, sorted.
func (c *Config) KindNames() []string {
	return slices.Sorted(maps.Keys(c.kinds()))
}

func (c *Config) kinds() map[string]Kind {
	if c.Kinds != nil {
		return c.Kinds
	}
	k := DefaultKinds()
	normalizeKinds(k)
	return k
}

func normalizeKinds(kinds map[string]Kind) {
	for name, k := range kinds {
		k.Start, k.Args, k.Resume, k.Model = cloneOrNil(k.Start), cloneOrNil(k.Args), cloneOrNil(k.Resume), cloneOrNil(k.Model)
		k.NoDaemon = cloneOrNil(k.NoDaemon)
		k.Effort, k.Name, k.FallbackModels = cloneOrNil(k.Effort), cloneOrNil(k.Name), cloneOrNil(k.FallbackModels)
		k.Subagents, k.NoSubagents = cloneOrNil(k.Subagents), cloneOrNil(k.NoSubagents)
		k.MCPAllow, k.MCPDisable, k.ProjectUntrust = cloneOrNil(k.MCPAllow), cloneOrNil(k.MCPDisable), cloneOrNil(k.ProjectUntrust)
		k.MCPDisableURL, k.MCPDisableCommand = cloneOrNil(k.MCPDisableURL), cloneOrNil(k.MCPDisableCommand)
		k.ProjectDocsOff, k.ToolOutput = cloneOrNil(k.ProjectDocsOff), cloneOrNil(k.ToolOutput)
		k.FullAccess = cloneOrNil(k.FullAccess)
		k.MCPStrict = cloneOrNil(k.MCPStrict)
		k.PluginDisable, k.PluginAllow = cloneOrNil(k.PluginDisable), cloneOrNil(k.PluginAllow)
		k.ExitKeys, k.StopAgentsKeys = cloneOrNil(k.ExitKeys), cloneOrNil(k.StopAgentsKeys)
		k.SwitchModel, k.DefaultModel = strings.TrimSpace(k.SwitchModel), strings.TrimSpace(k.DefaultModel)
		k.ResetModel = strings.TrimSpace(k.ResetModel)
		h := &k.HealthPatterns
		h.Refused, h.LoginRequired, h.ModelLimit = cloneOrNil(h.Refused), cloneOrNil(h.LoginRequired), cloneOrNil(h.ModelLimit)
		h.UsageLimit, h.Overloaded = cloneOrNil(h.UsageLimit), cloneOrNil(h.Overloaded)
		if len(k.Env) == 0 {
			k.Env = nil
		}
		k.Wrapper = strings.ToLower(strings.TrimSpace(k.Wrapper))
		if k.Wrapper == "" {
			k.Wrapper = WrapperAuto
		}
		if k.SessionSource == "" {
			k.SessionSource = SessionHerdr
		}
		k.OnPermissionPrompt = strings.ToLower(strings.TrimSpace(k.OnPermissionPrompt))
		if k.OnPermissionPrompt == "" {
			k.OnPermissionPrompt = PermissionDeny
		}
		k.OnHooksReview = strings.ToLower(strings.TrimSpace(k.OnHooksReview))
		if k.OnHooksReview == "" {
			k.OnHooksReview = HooksTrustOwn
		}
		k.ProjectMCP = strings.ToLower(strings.TrimSpace(k.ProjectMCP))
		if k.ProjectMCP == "" {
			k.ProjectMCP = ProjectMCPAllow
		}
		k.AfterDenyPrompt = strings.TrimSpace(k.AfterDenyPrompt)
		kinds[name] = k
	}
}
