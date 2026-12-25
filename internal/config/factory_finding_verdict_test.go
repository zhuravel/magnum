package config

import (
	"slices"
	"testing"
	"time"
)

// The verdicts on optional findings run by default on a model without tools;
// a file replaces a key and keeps the others, and an empty command turns
// them off.
func TestTheFindingVerdictsRunByDefaultWithoutToolsAndTakeAKeyAlone(t *testing.T) {
	loaded, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.finding_verdict]\ntimeout = \"90s\"\n")
	if err != nil {
		t.Fatal(err)
	}
	v := loaded.Factory.FindingVerdict
	if i := slices.Index(v.Command, "--tools"); i < 0 || v.Command[i+1] != "" {
		t.Errorf("command = %q, want one that gives the model no tools", v.Command)
	}
	if v.Timeout.Duration != 90*time.Second || v.Prompt != "factory-verdict.md" {
		t.Errorf("verdicts = %+v, want the file's timeout and the default prompt", v)
	}
	if def := DefaultFactory().FindingVerdict; !slices.Equal(def.Command, v.Command) {
		t.Errorf("config.defaults.toml runs %q, the built-in default %q", v.Command, def.Command)
	}
	loaded, err = loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml+"\n[factory.finding_verdict]\ncommand = []\n")
	if err != nil {
		t.Fatal(err)
	}
	if c := loaded.Factory.FindingVerdict.Command; len(c) != 0 {
		t.Errorf("command = %q, want none", c)
	}
}

func TestAFindingVerdictWithoutAPromptATimeoutOrACommandsNameIsRefused(t *testing.T) {
	for want, change := range map[string]func(*FactoryFindingVerdict){
		"factory.finding_verdict.prompt":  func(v *FactoryFindingVerdict) { v.Prompt = "" },
		"factory.finding_verdict.timeout": func(v *FactoryFindingVerdict) { v.Timeout = Duration{} },
		"factory.finding_verdict.command": func(v *FactoryFindingVerdict) { v.Command = []string{" "} },
	} {
		cfg, err := loadCommittedWithLocal(t, testLocalConfig+factoryRepoToml)
		if err != nil {
			t.Fatal(err)
		}
		change(&cfg.Factory.FindingVerdict)
		wantError(t, cfg.Validate(), want)
	}
}
