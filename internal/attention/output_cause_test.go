package attention

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func bundlerNative(t *testing.T) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "bundler_native.txt"))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// A gem whose C code does not compile prints "Failed to build gem native
// extension" first, which every gem and every fault share: the compiler's own
// error names the cause, and without one the gem that did not install.
func TestANativeBuildsCauseIsTheCompilersErrorThenTheGem(t *testing.T) {
	out := bundlerNative(t)
	msg := func(output string) string {
		return "3 attempts on abc1234: checkout in review1: slots: deps review1: bin/setup-deps: mise -C /pool/example exited 5: " + output
	}
	if got := Explain(KindFailed, msg(out), "talkable#1").Cause; got != "fatal error: 'jemalloc/jemalloc.h' file not found" {
		t.Errorf("cause = %q", got)
	}
	var without []string
	for l := range strings.SplitSeq(out, "\n") {
		if !strings.Contains(l, "fatal error:") {
			without = append(without, l)
		}
	}
	if got := Explain(KindFailed, msg(strings.Join(without, "\n")), "talkable#1").Cause; got != "An error occurred while installing ruby-jemalloc (0.4.2)" {
		t.Errorf("cause without a compiler's error = %q", got)
	}
}

// A line of a Ruby backtrace says where, never what: the error line above the
// frames is the cause, without its own frame.
func TestABacktraceFrameIsNeverTheCause(t *testing.T) {
	const boot = "/opt/ruby/4.1.0/lib/ruby/4.1.0/bundler/definition.rb:691:in 'Bundler::Definition#materialize': Gems are absent: json-2.9.1 (Bundler::GemNotFound)\n" +
		"\tfrom /opt/ruby/4.1.0/lib/ruby/4.1.0/bundler/setup.rb:32:in '<top (required)>'\n" +
		"\t ... 4 levels...\n" +
		"\tfrom bin/rails:3:in '<main>'"
	got := Explain(KindFailed, "checkout in review1: slots: deps review1: bin/setup-deps: mise -C /p exited 1: "+boot, "talkable#1").Cause
	if want := "Gems are absent: json-2.9.1 (Bundler::GemNotFound)"; got != want {
		t.Errorf("cause = %q, want %q", got, want)
	}
	for line, frame := range map[string]bool{
		"from bin/rails:3:in '<main>'":                      true,
		"from bin/rails:3:in `<main>'":                      true,
		"/x/bin/rails:4:in `<main>'":                        true,
		"3: from bin/rails:3:in `require'":                  true,
		"... 12 levels...":                                  true,
		"from /pool dir/app.rb:3":                           true,
		"":                                                  false,
		"app.rb:3:in 'load': no such table (LoadError)":     false,
		"fetched 3 of 4 from example.com":                   false,
		"Mysql2::Error: Table 'offers' doesn't exist":       false,
		"./stats.h:9:10: fatal error: 'a.h' file not found": false,
	} {
		if got := BacktraceFrame(line); got != frame {
			t.Errorf("BacktraceFrame(%q) = %v", line, got)
		}
	}
}
