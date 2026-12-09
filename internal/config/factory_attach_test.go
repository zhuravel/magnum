package config

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// [factory.repo.qa] attach is the command that uploads a retake's images: an
// argv list (never a shell line) whose program is its first element, with
// {repo} and {number} in an argument and one element of exactly {files}. No
// other placeholder is known, and {files} is no part of a longer element.
func TestAttachIsAnArgvListWithKnownPlaceholders(t *testing.T) {
	const block = `
  [factory.repo.qa]
  when = "bin/user-facing"
  url = "http://app.example.localhost:{port}"
`
	for name, tc := range map[string]struct {
		attach string // the key's line, "" for none
		want   []string
		err    string // a fragment of the one error, "" for none
	}{
		"unset":                  {"", nil, ""},
		"an empty list":          {`attach = []`, nil, ""},
		"every placeholder":      {`attach = ["bin/upload", "{repo}", "{number}", "{files}"]`, []string{"bin/upload", "{repo}", "{number}", "{files}"}, ""},
		"a placeholder in text":  {`attach = ["/opt/bin/upload", "--repo={repo}", "--pr={number}", "{files}"]`, []string{"/opt/bin/upload", "--repo={repo}", "--pr={number}", "{files}"}, ""},
		"files alone":            {`attach = ["upload", "{files}"]`, []string{"upload", "{files}"}, ""},
		"an unbalanced brace":    {`attach = ["upload", "--tag={x", "{files}"]`, []string{"upload", "--tag={x", "{files}"}, ""},
		"no program":             {`attach = ["", "{files}"]`, nil, "attach is an argv list, not a shell line"},
		"a blank program":        {`attach = ["  ", "{files}"]`, nil, "attach is an argv list, not a shell line"},
		"a shell line":           {`attach = ["bin/upload --pr {number} {files}"]`, nil, "attach is an argv list, not a shell line"},
		"a program with args":    {`attach = ["bin/upload --verbose", "{files}"]`, nil, "attach is an argv list, not a shell line"},
		"no files":               {`attach = ["bin/upload", "{repo}", "{number}"]`, nil, "no {files} element"},
		"only a program":         {`attach = ["bin/upload"]`, nil, "no {files} element"},
		"an unknown one":         {`attach = ["bin/upload", "{path}", "{files}"]`, nil, "{path}"},
		"an empty one":           {`attach = ["bin/upload", "{}", "{files}"]`, nil, "{}"},
		"one in the program":     {`attach = ["{repo}-upload", "{unknown}", "{files}"]`, nil, "{unknown}"},
		"files in a longer one":  {`attach = ["bin/upload", "--files={files}"]`, nil, "{files} must be an element of its own"},
		"files twice in text":    {`attach = ["bin/upload", "{files},{files}", "{repo}"]`, nil, "{files} must be an element of its own"},
		"files and a longer one": {`attach = ["bin/upload", "{files}", "x{files}"]`, nil, "{files} must be an element of its own"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg, err := loadCommittedWithLocal(t, testLocalConfig+qaRepoToml+block+"  "+tc.attach+"\n")
			if tc.err != "" {
				wantError(t, err, "factory repo", "qa.attach", tc.err)
				if errs := validateErrs(err); len(errs) != 1 {
					t.Errorf("%d errors, want the one of %s alone: %v", len(errs), name, errs)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			r, _ := cfg.FactoryRepo("talkable/talkable")
			if r.QA == nil {
				t.Fatal("the repository has no QA")
			}
			if len(tc.want) == 0 && len(r.QA.Attach) != 0 || !slices.Equal(r.QA.Attach, tc.want) {
				t.Errorf("qa.attach = %q, want %q", r.QA.Attach, tc.want)
			}
		})
	}
}

// The program of attach expands ~ (Load), as a staging sign_in's does: the
// factory runs the list without a shell, which would not. Its arguments stay
// as written, and a layer's decoded list is left as it was.
func TestAttachProgramExpandsItsHome(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	cfg := validQAConfig()
	layer := []string{"~/bin/upload", "~/not-the-program", "{files}"}
	cfg.Factory.Repos[0].QA.Attach = layer
	cfg.expandFactory()
	got := cfg.Factory.Repos[0].QA.Attach
	if want := []string{filepath.Join(home, "bin", "upload"), "~/not-the-program", "{files}"}; !slices.Equal(got, want) {
		t.Fatalf("attach %q, want %q: the program expands, its arguments stay", got, want)
	}
	if layer[0] != "~/bin/upload" {
		t.Errorf("the layer's entry became %q", layer[0])
	}
	if err := cfg.Validate(); err != nil {
		t.Fatal(err)
	}
}

// AttachArgs renders the list for one PR: {repo} and {number} in an
// argument, and the element {files} as one argument per file, the caller's
// own (each <path>#<token>), in order, none when it has no file. A list the
// block leaves unset renders nil, and the block's own slice stays as it was.
func TestAttachArgsRendersTheFilesOneArgumentEach(t *testing.T) {
	q := FactoryQA{Attach: []string{"bin/upload", "--repo={repo}", "--pr", "{number}", "{files}", "--done"}}
	files := []string{"/run/pages/01.png#shot-1", "/run/pages/02.png#shot-2"}
	want := []string{"bin/upload", "--repo=example/shop", "--pr", "42", "/run/pages/01.png#shot-1", "/run/pages/02.png#shot-2", "--done"}
	if got := q.AttachArgs("example/shop", 42, files); !slices.Equal(got, want) {
		t.Errorf("AttachArgs = %q, want %q", got, want)
	}
	if got, want := q.AttachArgs("example/shop", 7, files[:1]), []string{"bin/upload", "--repo=example/shop", "--pr", "7", "/run/pages/01.png#shot-1", "--done"}; !slices.Equal(got, want) {
		t.Errorf("AttachArgs of one file = %q, want %q", got, want)
	}
	if got, want := q.AttachArgs("example/shop", 7, nil), []string{"bin/upload", "--repo=example/shop", "--pr", "7", "--done"}; !slices.Equal(got, want) {
		t.Errorf("AttachArgs of no file = %q, want %q", got, want)
	}
	if !slices.Equal(q.Attach, []string{"bin/upload", "--repo={repo}", "--pr", "{number}", "{files}", "--done"}) {
		t.Errorf("AttachArgs changed the block's list: %q", q.Attach)
	}
	// A file named like a placeholder is no placeholder: each is rendered once.
	if got := q.AttachArgs("example/{number}", 1, []string{"/run/{repo}.png#a"}); !slices.Contains(got, "--repo=example/{number}") || !slices.Contains(got, "/run/{repo}.png#a") {
		t.Errorf("AttachArgs rendered a placeholder inside a value: %q", got)
	}
	for _, unset := range []FactoryQA{{}, {Attach: []string{}}} {
		if got := unset.AttachArgs("example/shop", 42, files); got != nil {
			t.Errorf("AttachArgs of an unset list = %q, want nil", got)
		}
	}
	if strings.Contains(strings.Join(q.AttachArgs("example/shop", 42, files), " "), "{") {
		t.Error("AttachArgs left a placeholder in its arguments")
	}
}
