// Package magnum holds what the binary embeds from the repository root.
package magnum

import _ "embed"

// DefaultConfig is config.defaults.toml: the built-in configuration (agent
// kinds, roles, daemon defaults, every key documented). The user's
// ~/.config/magnum/config.toml layers over it.
//
//go:embed config.defaults.toml
var DefaultConfig []byte

// Skill is skills/magnum-review/SKILL.md: the judge's skill, which an
// installed binary (no checkout) hands to its judges through the daemon's
// startup copy (config.EmbeddedSkill).
//
//go:embed skills/magnum-review/SKILL.md
var Skill []byte

// FixSkill is skills/magnum-fix/SKILL.md: the fix role's skill, which an
// installed binary hands to its fixer the same way (config.EmbeddedFixSkill).
//
//go:embed skills/magnum-fix/SKILL.md
var FixSkill []byte

// SessionSkill is skills/magnum-session/SKILL.md: how a chat session a
// person talks to works on a PR magnum watches. `magnum hooks install`
// writes it among the skills of Claude Code and Codex; no role of magnum's
// is handed it.
//
//go:embed skills/magnum-session/SKILL.md
var SessionSkill []byte

// PluginManifest and PluginScript are the herdr plugin (herdr-plugin.toml,
// scripts/magnum-ctl.sh), which `magnum install --plugin` writes out for an
// installed binary to link (a checkout links itself).
//
//go:embed herdr-plugin.toml
var PluginManifest []byte

//go:embed scripts/magnum-ctl.sh
var PluginScript []byte

// AgentHookScript is hooks/magnum-agent-hook.sh: the hook script Claude Code
// and Codex run on their Stop, StopFailure, PermissionRequest,
// SessionStart, SessionEnd and Interrupt hooks, with its agent left to fill
// in (agenthooks.Script renders it, agenthooks.ScriptHeader reads an
// installed copy back).
//
//go:embed hooks/magnum-agent-hook.sh
var AgentHookScript []byte
