package slots

import (
	"context"
	"os"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/store"
)

// ToolReport is what is known of one of a pool's mise_tools: the selector
// the config has, the version the pool adopted, the last one whose trial
// failed, the version each slot's local mise file names, and those
// installed on the machine. Unknown says what could not be read.
type ToolReport struct {
	Selector  string            `json:"selector"`
	Adopted   *PoolTool         `json:"adopted,omitempty"`
	Failed    *ToolTrial        `json:"failed_trial,omitempty"`
	Slots     map[string]string `json:"slots,omitempty"`
	Installed []InstalledTool   `json:"installed,omitempty"`
	Unknown   []string          `json:"unknown,omitempty"`
}

// InstalledTool is an installed version and when its folder last changed,
// about when it was installed.
type InstalledTool struct {
	Version string    `json:"version"`
	At      time.Time `json:"at,omitzero"`
}

// Report reads what is known of pool's mise_tools, by tool. It changes
// nothing, and reads of a slot's file the versions alone, never its
// environment.
func (s ToolSource) Report(ctx context.Context, pool config.Pool, sls []store.Slot) map[string]ToolReport {
	rendered := map[string]map[string]string{}
	for _, sl := range sls {
		if b, err := readRendered(sl.Path, MiseLocalName(sl.MainClone)); err == nil {
			rendered[sl.Name] = miseToolVersions(b)
		}
	}
	out := map[string]ToolReport{}
	for tool, sel := range pool.MiseTools {
		r := ToolReport{Selector: sel, Slots: map[string]string{}}
		var adopted PoolTool
		if raw, err := readToolKV(ctx, s.Get, KVPoolTool(pool.Repo, tool), &adopted); err != nil {
			r.Unknown = append(r.Unknown, "the adopted version")
		} else if raw != "" {
			r.Adopted = &adopted
		}
		var trial ToolTrial
		if raw, err := readToolKV(ctx, s.Get, KVPoolToolTrial(pool.Repo, tool), &trial); err != nil {
			r.Unknown = append(r.Unknown, "the last failed trial")
		} else if raw != "" && !trial.elsewhere() {
			r.Failed = &trial
		}
		for name, versions := range rendered {
			if v := versions[tool]; v != "" {
				r.Slots[name] = v
			}
		}
		list, err := s.listInstalled(ctx, tool)
		if err != nil {
			r.Unknown = append(r.Unknown, "the installed versions")
		}
		for _, v := range list {
			in := InstalledTool{Version: v.Version}
			if info, err := os.Stat(v.Path); v.Path != "" && err == nil {
				in.At = info.ModTime()
			}
			r.Installed = append(r.Installed, in)
		}
		out[tool] = r
	}
	return out
}
