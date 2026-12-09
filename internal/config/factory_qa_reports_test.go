package config

import (
	"path/filepath"
	"testing"
)

// [factory] qa_reports_dir is empty by default (no copy of a staging QA
// walk's PDF report), in the Go defaults and the embedded file alike, and
// the empty key is valid.
func TestTheFactoryCopiesNoQAReportsByDefault(t *testing.T) {
	if got := DefaultFactory().QAReportsDir; got != "" {
		t.Errorf("DefaultFactory().QAReportsDir = %q, want none", got)
	}
	cfg, err := loadCommittedWithLocal(t, testLocalConfig)
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := cfg.Factory.QAReportsPath("/home/alice"); ok || got != "" {
		t.Errorf("QAReportsPath with the key empty = %q, %v; want no copy", got, ok)
	}
	if err := validFactoryConfig().Validate(); err != nil {
		t.Errorf("the empty qa_reports_dir is refused: %v", err)
	}
}

// The folder of the copies is an absolute path as it is, or one that starts
// with ~/, expanded to the home it is asked with, at use time.
func TestTheQAReportsFolderExpandsTheHomeAtUseTime(t *testing.T) {
	cfg := validFactoryConfig()
	for _, tc := range []struct {
		dir, home, want string
		ok              bool
	}{
		{"~/QA-reports", "/home/alice", "/home/alice/QA-reports", true},
		{"~/QA/reports/", "/home/alice", "/home/alice/QA/reports", true},
		{"/srv/qa/../qa-reports", "/home/alice", "/srv/qa-reports", true},
		{"  ~/QA-reports  ", "/home/alice", "/home/alice/QA-reports", true},
		{"~/QA-reports", "", "", false},     // no home to expand to
		{"~/QA-reports", "home", "", false}, // a relative home is none
		{"", "/home/alice", "", false},
	} {
		cfg.Factory.QAReportsDir = tc.dir
		if err := cfg.Validate(); err != nil {
			t.Errorf("qa_reports_dir %q is refused: %v", tc.dir, err)
		}
		got, ok := cfg.Factory.QAReportsPath(tc.home)
		if got != filepath.FromSlash(tc.want) || ok != tc.ok {
			t.Errorf("QAReportsPath(%q) of %q = %q, %v; want %q, %v", tc.home, tc.dir, got, ok, tc.want, tc.ok)
		}
	}
	loaded, err := loadCommittedWithLocal(t, testLocalConfig+"\n[factory]\nqa_reports_dir = \"~/QA-reports\"\n")
	if err != nil {
		t.Fatal(err)
	}
	if got, ok := loaded.Factory.QAReportsPath("/home/alice"); !ok || got != "/home/alice/QA-reports" {
		t.Errorf("QAReportsPath of a loaded ~/QA-reports = %q, %v", got, ok)
	}
}

// A relative folder would land wherever the daemon's working directory is,
// so validation refuses it, naming the key.
func TestTheQAReportsFolderMustBeAbsoluteOrStartWithTheHome(t *testing.T) {
	for _, dir := range []string{"QA-reports", "./QA-reports", "../QA-reports", "~", "~alice/QA-reports"} {
		cfg := validFactoryConfig()
		cfg.Factory.QAReportsDir = dir
		wantError(t, cfg.Validate(), "factory.qa_reports_dir", dir)
		if got, ok := cfg.Factory.QAReportsPath("/home/alice"); ok {
			t.Errorf("QAReportsPath of the refused %q = %q, want none", dir, got)
		}
	}
}
