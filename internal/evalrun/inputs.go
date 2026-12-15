package evalrun

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum"
	"github.com/zhuravel/magnum/internal/config"
)

// Inputs is a hash (12 hex) of what a replay's review reads besides the PR
// and the notes (eval.Run.Inputs): every role's config with the model it
// resolves to and its kind's config, the prompt files the roles name as they
// resolve now (the checkout's prompts_dir, else the embedded ones), with the
// judge prompts' partials file (config.SharedPrompt) their blocks come from, each
// judge's skill file, the stakes lines of the [[watch]] and [[repo]] blocks
// (what the judge and the reviewers size a harm against) and their
// team_authors lists (whose PRs get the strict review), the judge's
// [pipeline] strict_hold when on (whether that review waits for the operator),
// and the simplification caps the judge posts by: the pipeline table's
// max_simplifications in effect and each [[repo]] block's that is set
// (config.Config.MaxSimplificationsFor), and with [jira] on the site and the
// account the judge reads the PR's ticket from (not the token file). The
// texts count, not where they are: a judge's skill path is left out of its
// role config, so a candidate directory with the same texts as the checkout
// has its inputs (a landed candidate's replays are the next baseline).
// magnum's own code is not part of it. "" without a config.
func Inputs(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return inputsOf(cfg, cfg.RolesFor(nil), true, "")
}

// ReviewerInputs is the part of Inputs the reviewer roles read
// (eval.Run.ReviewerInputs): the same hash over the roles that are not
// judges, with the stakes lines and team lists the reviewers read too and
// without the simplification caps and [jira], which only the judges read, so a change to
// a judge's prompts, skill, caps or ticket leaves it alone and a judge-only
// replay can take the reports of a full replay whose reviewers read what its
// own would (eval.FullReplayFor). "" without a config.
func ReviewerInputs(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return inputsOf(cfg, slices.DeleteFunc(cfg.RolesFor(nil), func(r config.Role) bool { return r.Judge }), false, "")
}

// noCodexInputs are the Inputs of a replay of a flagged PR's case, whose
// watch w names the roles magnum's rounds of the PR run, none on Codex
// (RunCase: flaggedReplay), which the replay records as its own
// (eval.CaseRun.Inputs): the same hash over those roles alone, with a mark
// that no other inputs carry, so that no replay with Codex is the baseline
// of one without it, nor the other way round, even where the roles hash
// alike.
func noCodexInputs(cfg *config.Config, w *config.Watch) string {
	return inputsOf(cfg, cfg.RolesFor(w), true, "without codex")
}

// LocalReviewInputs are the Inputs of a local round reviewed with cfg
// (LocalReviewConfig: its reviewer reads the factory's local reviewer
// prompt, LocalReviewPrompt, where cfg's names the posted one), which a
// local case's replay records as its own (eval.CaseRun.Inputs) and the skill
// gate matches a local case's stored replays on. An edit of the posted
// reviewer prompt, which no local round reads, leaves them alone.
func LocalReviewInputs(cfg *config.Config) string {
	if cfg == nil {
		return ""
	}
	return Inputs(LocalReviewConfig(cfg))
}

// inputsOf hashes mark (none for Inputs and ReviewerInputs, which hash as
// before it existed), the inputs of roles, then the stakes lines and the
// team lists, then, with judges, the simplification caps and [jira].
func inputsOf(cfg *config.Config, roles []config.Role, judges bool, mark string) string {
	h := sha256.New()
	write := func(parts ...string) {
		for _, p := range parts {
			fmt.Fprintf(h, "%d:%s\n", len(p), p)
		}
	}
	if mark != "" {
		write("mark", mark)
	}
	for _, r := range roles {
		at := r
		at.Skill = "" // its text is hashed below
		role, _ := json.Marshal(at)
		kind, _ := json.Marshal(cfg.Kinds[r.Kind])
		write("role", string(role), cfg.RoleModel(r), string(kind))
		shared := ""
		for _, k := range config.PromptKinds {
			name := r.PromptFile(k)
			if name == "" {
				continue
			}
			text := "(missing)"
			if p, err := cfg.ResolvePrompt(name); err == nil {
				text, shared = p.Text, cmp.Or(shared, p.Shared)
			}
			write("prompt", k, name, text)
		}
		if shared != "" {
			// The blocks the role's judge prompts include; a role without
			// one (every reviewer) hashes as before the file existed.
			write("prompt", "shared", config.SharedPrompt, shared)
		}
		if r.Judge {
			write("skill", skillText(config.SkillPath(r.Skill, cfg.Layout)))
		}
	}
	for _, l := range stakesLines(cfg) {
		write("stakes", l.key, l.line)
	}
	for _, l := range teamLines(cfg) {
		write("team_authors", l.key, l.line)
	}
	if judges {
		// The judge's prompts hold a strict review for the operator's key only
		// with [pipeline] strict_hold, which a template reads but no prompt
		// text records; off (the default) writes nothing.
		if cfg.Pipeline.StrictHold {
			write("strict_hold", "on")
		}
		// A repository without a block of its own posts by the pipeline table's cap.
		write("max_simplifications", "pipeline", strconv.Itoa(cfg.MaxSimplificationsFor("")))
		for _, l := range simplificationCaps(cfg) {
			write("max_simplifications", l.key, l.line)
		}
		// The judge reads the PR's Jira ticket from this site as this
		// account; with [jira] off nothing is written, so such a config
		// hashes as before the ticket counted. The token file is no input.
		if cfg.Jira.On() {
			write("jira", cfg.Jira.URL, cfg.Jira.User)
		}
		// The judge reads a Linear issue too with [linear] on (the account is
		// the key's, a secret, so on is all that counts); off writes nothing.
		if cfg.Linear.On() {
			write("linear", "on")
		}
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// blockLine is a value of a config block with the block it comes from.
type blockLine struct{ key, line string }

// stakesLines are the stakes lines of cfg's [[watch]] and [[repo]] blocks
// that are set (config.StakesFor reads only those), each with the block's
// kind and name in lower case, the way the blocks are looked up, sorted by
// that key so the order in the file is not an input (byKey). A config that
// sets none has none, so its hash is what it was before the lines counted.
func stakesLines(cfg *config.Config) []blockLine {
	var out []blockLine
	for _, w := range cfg.Watches {
		if w.Stakes != "" {
			out = append(out, blockLine{"watch " + strings.ToLower(w.Owner), w.Stakes})
		}
	}
	for _, r := range cfg.Repos {
		if r.Stakes != "" {
			out = append(out, blockLine{"repo " + strings.ToLower(r.Repo), r.Stakes})
		}
	}
	return byKey(out)
}

// teamLines are the team_authors lists of cfg's [[watch]] and [[repo]]
// blocks that set one (config.StrictAuthor reads only those: whose PRs get
// the strict review), each joined by commas and keyed and sorted as
// stakesLines are. A config that sets none hashes as before they counted.
func teamLines(cfg *config.Config) []blockLine {
	var out []blockLine
	for _, w := range cfg.Watches {
		if len(w.TeamAuthors) > 0 {
			out = append(out, blockLine{"watch " + strings.ToLower(w.Owner), strings.Join(w.TeamAuthors, ",")})
		}
	}
	for _, r := range cfg.Repos {
		if len(r.TeamAuthors) > 0 {
			out = append(out, blockLine{"repo " + strings.ToLower(r.Repo), strings.Join(r.TeamAuthors, ",")})
		}
	}
	return byKey(out)
}

// simplificationCaps are the max_simplifications of cfg's [[repo]] blocks
// that set one (0 is the pipeline table's, which inputsOf hashes on its
// own), keyed and sorted as stakesLines are.
func simplificationCaps(cfg *config.Config) []blockLine {
	var out []blockLine
	for _, r := range cfg.Repos {
		if r.MaxSimplifications > 0 {
			out = append(out, blockLine{"repo " + strings.ToLower(r.Repo), strconv.Itoa(r.MaxSimplifications)})
		}
	}
	return byKey(out)
}

// byKey sorts lines by their key; two blocks with one key (two watches of
// an owner) keep their order in the file.
func byKey(lines []blockLine) []blockLine {
	slices.SortStableFunc(lines, func(a, b blockLine) int { return strings.Compare(a.key, b.key) })
	return lines
}

// skillText is the text of the judge skill at src (config.SkillPath).
func skillText(src string) string {
	if src == config.EmbeddedSkill {
		return string(magnum.Skill)
	}
	b, err := os.ReadFile(src)
	if err != nil {
		return "(unreadable)"
	}
	return string(b)
}
