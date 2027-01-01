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

// A Ruby file that does not parse prints its path first, and the line and
// the reason some twenty lines below: what you read has all three.
func TestARubySyntaxErrorsCauseIsItsLineAndReason(t *testing.T) {
	const head = "Browserslist: browsers data (caniuse-lite) is 13 months old. Please run:\nbin/rails aborted!\n" +
		"SyntaxError: --> /pool/review1/lib/tasks/seed.rake\n\nunexpected ')'; expected an argument\nInvalid yield\n\n" +
		"  377  module Seed\n> 581        yield(\n> 585        )\n  601  end\n\n"
	const excerpt = "  583 |         'EXAMPLE' => example,\n> 584 | ... ,\n      |     ^ unexpected ')'; expected an argument\n  585 |       )\n"
	const tail = "/pool/review1/Rakefile:4:in '<main>'\nbin/rails:4:in '<main>'\n(See full trace by running task with --trace)\n"
	for name, c := range map[string]struct{ out, want string }{
		"one error": {head + "/pool/review1/lib/tasks/seed.rake:584: syntax error found (SyntaxError)\n" + excerpt + tail,
			"SyntaxError: /pool/review1/lib/tasks/seed.rake:584: unexpected ')'; expected an argument"},
		"more errors": {head + "/pool/review1/lib/tasks/seed.rake:584: syntax errors found (SyntaxError)\n" + excerpt +
			"> 590 | end end\n      |     ^~~ unexpected 'end', ignoring it\n" + tail,
			"SyntaxError: /pool/review1/lib/tasks/seed.rake:584: unexpected ')'; expected an argument"},
		"no excerpt": {head + tail, "SyntaxError: --> /pool/review1/lib/tasks/seed.rake"},
	} {
		if got := ShownCause(c.out); got != c.want {
			t.Errorf("%s: cause = %q, want %q", name, got, c.want)
		}
		if got := OutputCause(c.out); got != "SyntaxError: --> /pool/review1/lib/tasks/seed.rake" {
			t.Errorf("%s: OutputCause = %q, want the line as printed", name, got)
		}
	}
}

// A gem built with Rust stops with a panic, whose message comes after the
// place that raised it: what you read is the gem with that message, wherever
// Bundler broke the lines, while OutputCause stays the gem's line as printed,
// which the engine looks for in the stored errors of other PRs.
func TestARustBuildsCauseIsItsPanic(t *testing.T) {
	const head = "Gem::Ext::BuildError: ERROR: Failed to build gem native extension.\n\nchecking for cargo... no\n"
	const tail = "\nwarning: build failed, waiting for other jobs to finish...\nmake: *** [Makefile:573: target/release/libexample.so] Error 101\n\n" +
		"An error occurred while installing example (2.10.1), and Bundler cannot\ncontinue.\n"
	for name, c := range map[string]struct{ panic, want string }{
		"broken lines": {"thread 'main' (2593501) panicked at\n/pool/cargo/bindgen-0.72.1/lib.rs:616:27:\n" +
			"Unable to find libclang: \"couldn't find any valid shared libraries matching:\n['libclang.so', 'libclang-*.so'], set the\n`LIBCLANG_PATH` environment variable\"",
			"An error occurred while installing example (2.10.1): Unable to find libclang: \"couldn't find any valid shared libraries matching:"},
		"whole lines": {"thread 'main' panicked at /pool/cargo/bindgen-0.72.1/lib.rs:616:27:\nUnable to find libclang: \"no such library\"",
			"An error occurred while installing example (2.10.1): Unable to find libclang: \"no such library\""},
		"the compiler's error first": {"thread 'main' panicked at /pool/cargo/cc/lib.rs:1:2:\ncc failed\nexample.c:3:10: fatal error: 'example.h' file not found",
			"fatal error: 'example.h' file not found"},
		"no place": {"thread 'main' panicked at once\nand said no more", "An error occurred while installing example (2.10.1)"},
	} {
		out := head + c.panic + tail
		if got := ShownCause(out); got != c.want {
			t.Errorf("%s: cause = %q, want %q", name, got, c.want)
		}
		if got := OutputCause(out); !strings.Contains(out, got) || strings.Contains(got, "libclang") {
			t.Errorf("%s: OutputCause = %q, want a line of the output as printed, without the panic", name, got)
		}
	}
	// A panic outside a gem's build is no gem's cause.
	const run = "error: the check failed\nthread 'main' panicked at src/main.rs:3:1:\nboom\n"
	if got := ShownCause(run); got != "error: the check failed" {
		t.Errorf("a panic without a build: cause = %q", got)
	}
}

// A failed rake task ends in a trailer, and puts its error on the line after
// "aborted!": an error whose class holds no "Error:" of its own was passed
// over for "(See full trace by running task with --trace)".
func TestAnAbortedRakeTasksCauseIsTheLineAfterAborted(t *testing.T) {
	const trailer = "\nTasks: TOP => db:schema:load\n(See full trace by running task with --trace)\n"
	for name, c := range map[string]struct{ out, want string }{
		"a class of its own": {"bin/rails aborted!\nActiveRecord::NoDatabaseError: Unknown database 'example__review4'\n/example/bin/rails:4:in `<main>'" + trailer,
			"ActiveRecord::NoDatabaseError: Unknown database 'example__review4'"},
		"after a warning": {"warning: cannot read the cache\nrake aborted!\n\nMysql2::Error: Table 'offers' doesn't exist" + trailer, "Mysql2::Error: Table 'offers' doesn't exist"},
		"no aborted!":     {"Run `bin/rails db:migrate` to update your database then try again." + trailer, "Run `bin/rails db:migrate` to update your database then try again."},
		"a migration": {"bin/rails aborted!\nStandardError: An error has occurred, all later migrations canceled:\n\nMysql2::Error: Duplicate column name 'status'" + trailer,
			"Mysql2::Error: Duplicate column name 'status'"},
		"a migration as a newer rake prints it": {"rake aborted!\nStandardError: An error has occurred, this and all later migrations canceled: (StandardError)\n\nNameError: undefined local variable 'x'" + trailer,
			"NameError: undefined local variable 'x'"},
		"an error before aborted!": {"psql:db/structure.sql:42: ERROR:  relation \"users\" already exists\nbin/rails aborted!\nfailed to execute:\npsql --file db/structure.sql" + trailer,
			"psql:db/structure.sql:42: ERROR:  relation \"users\" already exists"},
		"a migration with no more": {"bin/rails aborted!\nStandardError: An error has occurred, this and all later migrations canceled:\n" + trailer,
			"StandardError: An error has occurred, this and all later migrations canceled:"},
		"a bell alone":  {"rake aborted!\n\x07\nMysql2::Error: missing table\ncleanup complete\n", "Mysql2::Error: missing table"},
		"nothing after": {"loading\nrake aborted!" + trailer, "rake aborted!"},
	} {
		if got := OutputCause(c.out); got != c.want {
			t.Errorf("%s: cause = %q, want %q", name, got, c.want)
		}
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

// webpackOutput is how webpack says on stdout why a build failed, and
// browserslistNotice what it printed on stderr then (2026-12-31).
const (
	webpackOutput = "assets by status 1.2 MiB [cached] 40 assets\n\n" +
		"\x1b[1m\x1b[31mERROR\x1b[39m\x1b[22m in \x1b[1m./app/packs/widget.js\x1b[39m\x1b[22m\n" +
		"\x1b[1mModule build \x1b[1m\x1b[31mfailed\x1b[39m\x1b[22m\x1b[1m (from ./node_modules/.pnpm/babel-loader@9.2.1/node_modules/babel-loader/lib/index.js):\n" +
		"\x1b[1m\x1b[31mError\x1b[39m\x1b[22m\x1b[1m: [BABEL]: Cannot find module '@babel/helper-plugin-utils'\n" +
		"Require stack:\n- /work/example.review1/node_modules/.pnpm/webpack@5.106.2/node_modules/webpack/lib/index.js\n\n" +
		"webpack 5.106.2 compiled with \x1b[1m\x1b[31m110 errors\x1b[39m\x1b[22m in 4756 ms\n"
	browserslistNotice = "Browserslist: browsers data (caniuse-lite) is 14 months old. Please run:\n" +
		"  npx update-browserslist-db@latest\n" +
		"  Why you should do it regularly: https://github.com/browserslist/update-db#readme\n"
)

// The notice about old browser data is no failure and never the cause; the
// build's own error is.
func TestABuildToolsNoticeIsNoCause(t *testing.T) {
	const want = "Error: [BABEL]: Cannot find module '@babel/helper-plugin-utils'"
	for _, c := range []struct {
		name, output, cause string
		names               bool
	}{
		{"the notice alone", browserslistNotice, "", false},
		{"a module of that name", browserslistNotice + "Error: Cannot find module 'update-browserslist-db'\n", "Error: Cannot find module 'update-browserslist-db'", true},
		{"the build's output", webpackOutput, want, true},
		{"both", webpackOutput + browserslistNotice, want, true},
		{"a last line that names nothing", "compiling\ndone in 3 s\n", "done in 3 s", false},
		{"a failed rake task", "rake aborted!\nMysql2::Gone\n", "Mysql2::Gone", true},
		{"nothing", "", "", false},
	} {
		if got := OutputCause(c.output); got != c.cause || NamesFailure(c.output) != c.names {
			t.Errorf("%s: cause %q, names a failure %v; want %q, %v", c.name, got, NamesFailure(c.output), c.cause, c.names)
		}
	}
}
