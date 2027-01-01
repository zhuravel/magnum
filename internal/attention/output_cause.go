package attention

import (
	"cmp"
	"regexp"
	"strings"
	"unicode"
)

var (
	// frameRe is one line of a Ruby backtrace: "from bin/rails:3:in '<main>'",
	// the same without "from", or numbered as Ruby 2.5 printed it.
	frameRe = regexp.MustCompile("^(?:(?:\\d+:\\s+)?from .+:\\d+(?::in .*)?|\\S+:\\d+:in ['`\"][^'`\"]*['`\"]|\\.\\.\\. \\d+ levels\\.\\.\\.)$")
	// uncaughtRe is the place Ruby puts before an uncaught error's message.
	uncaughtRe = regexp.MustCompile("^\\S+:\\d+:in ['`\"][^'`\"]*['`\"]: (\\S.*)$")
	// nativeBuildRe is what each failed build of a gem's C code prints, whatever failed.
	nativeBuildRe = regexp.MustCompile(`(?i)failed to build gem native extension`)
	compilerRe    = regexp.MustCompile(`\bfatal error: \S.*`)
	gemInstallRe  = regexp.MustCompile(`An error occurred while installing \S+ \([^)]+\)`)
	// migrationsCanceledRe is what a failed migration says before its error,
	// with the class Ruby 3.4 and later puts after a message.
	migrationsCanceledRe = regexp.MustCompile(`all later migrations canceled:(?: \(\S+\))?$`)
	// panicRe is a Rust program's panic; panicPlaceRe ends the line with the
	// place that raised it, which is the same line or, where Bundler broke
	// it, the next one.
	panicRe      = regexp.MustCompile(`^thread .*\bpanicked at\b`)
	panicPlaceRe = regexp.MustCompile(`\S:\d+:\d+:$`)
	// syntaxFileRe is the first line syntax_suggest prints of a Ruby file that
	// does not parse: the path alone. syntaxLineRe is Ruby's own line, with the
	// line number; syntaxWhyRe a line of the excerpt below it that says what is
	// wrong ("      |     ^ unexpected ')'; expected an argument").
	syntaxFileRe = regexp.MustCompile(`^SyntaxError: --> \S`)
	syntaxLineRe = regexp.MustCompile(`^(\S+:\d+): syntax errors? found(?: \(SyntaxError\))?$`)
	syntaxWhyRe  = regexp.MustCompile(`^\|\s*\^[\^~]*\s+(\S.*)$`)
)

// OutputCause is the line of a failed command's output that names the
// failure, whole: what Explain's cause of such an output is made of. "" for
// an output with no line but noise. It is text as the command printed it: the
// engine looks for it in the stored errors of other PRs.
func OutputCause(output string) string { return salient(cleanLines(PlainOutput(output))) }

// NamesFailure reports whether a line of output names a failure, so that
// OutputCause is that line, and not just the last one printed.
func NamesFailure(output string) bool { return failure(cleanLines(PlainOutput(output))) != "" }

// FromFailure is output from the line that names its failure on (OutputCause),
// or that line alone when the rest would read as another failure.
func FromFailure(output string) string {
	text := PlainOutput(output)
	cause := OutputCause(text)
	if before, _, ok := strings.Cut(text, cause); ok {
		if rest := text[strings.LastIndexByte(before, '\n')+1:]; OutputCause(rest) == cause {
			return rest
		}
	}
	return cause
}

// ShownCause is OutputCause for a person to read, never to look for in an
// output: the gem of a failed Rust build comes with the message of its panic,
// which stands elsewhere ("An error occurred while installing X (v): Unable
// to find libclang"), and a Ruby file that does not parse with its line and
// what Ruby found there ("SyntaxError: /app/a.rake:584: unexpected ')';
// expected an argument").
func ShownCause(output string) string {
	cause := OutputCause(output)
	if syntaxFileRe.MatchString(cause) || syntaxLineRe.MatchString(cause) {
		return cmp.Or(syntaxCause(cleanLines(PlainOutput(output))), cause)
	}
	if gemInstallRe.FindString(cause) != cause || cause == "" {
		return cause
	}
	if p := panicMessage(cleanLines(PlainOutput(output))); p != "" {
		return cause + ": " + p
	}
	return cause
}

// PlainOutput is a command's output without colors, a carriage return as the
// end of a line.
func PlainOutput(output string) string {
	return ansiRe.ReplaceAllString(strings.ReplaceAll(strings.ReplaceAll(output, "\r\n", "\n"), "\r", "\n"), "")
}

// BacktraceFrame reports a line of a Ruby backtrace: it says where an error
// was raised, never what failed.
func BacktraceFrame(line string) bool { return frameRe.MatchString(strings.TrimSpace(line)) }

// UncaughtError is a line without the place Ruby puts before an uncaught
// error's message ("app.rb:3:in 'load': no such table (LoadError)").
func UncaughtError(line string) string {
	if m := uncaughtRe.FindStringSubmatch(strings.TrimSpace(line)); m != nil {
		return m[1]
	}
	return line
}

// NativeBuildCause names the cause of a failed build of a gem's C code in a
// command's output: the compiler's "fatal error: …", else "An error occurred
// while installing X (v)"; "" when lines hold no such build, or neither.
func NativeBuildCause(lines []string) string {
	native, gem := false, ""
	for _, l := range lines {
		native = native || nativeBuildRe.MatchString(l)
		if gem == "" {
			gem = gemInstallRe.FindString(l)
		}
	}
	if !native && gem == "" {
		return ""
	}
	for _, l := range lines {
		if c := compilerRe.FindString(l); c != "" {
			return strings.TrimSpace(c)
		}
	}
	return gem
}

// AfterAborted is the error of a failed rake task: the first non-blank line
// after the last one that ends in "aborted!" ("rake aborted!", "bin/rails
// aborted!"), neither rake's trailer nor a frame of a backtrace, without the
// place Ruby puts before it; "" when there is none. A failed migration's
// "… all later migrations canceled:", the same for every fault, gives way to
// the error after it.
func AfterAborted(lines []string) string {
	at := -1
	for i, l := range lines {
		if strings.HasSuffix(strings.TrimSpace(l), "aborted!") {
			at = i
		}
	}
	if at < 0 {
		return ""
	}
	canceled := ""
	for _, l := range lines[at+1:] {
		l = strings.TrimSpace(ansiRe.ReplaceAllString(l, ""))
		switch {
		case !strings.ContainsFunc(l, unicode.IsGraphic) || RakeTrailer(l) || BacktraceFrame(l):
		case canceled == "" && migrationsCanceledRe.MatchString(l):
			canceled = UncaughtError(l)
		default:
			return UncaughtError(l)
		}
	}
	return canceled
}

// RakeTrailer reports a line of the trailer that a failed rake task prints
// after its error.
func RakeTrailer(line string) bool {
	line = strings.TrimSpace(line)
	return line == "(See full trace by running task with --trace)" || strings.HasPrefix(line, "Tasks: TOP =>")
}

// syntaxCause is the place of the first Ruby syntax error in lines and what
// Ruby says is wrong there, "" when they do not name both.
func syntaxCause(lines []string) string {
	at := ""
	for _, l := range lines {
		if m := syntaxLineRe.FindStringSubmatch(l); m != nil {
			at = cmp.Or(at, m[1])
		} else if m := syntaxWhyRe.FindStringSubmatch(l); m != nil && at != "" {
			return "SyntaxError: " + at + ": " + m[1]
		}
	}
	return ""
}

// panicMessage is the first line of the message of the first Rust panic in
// lines that has one: the line after the panic's place. "" without one.
func panicMessage(lines []string) string {
	for i, l := range lines {
		if !panicRe.MatchString(strings.TrimSpace(l)) {
			continue
		}
		for j := i; j <= i+1 && j+1 < len(lines); j++ {
			if panicPlaceRe.MatchString(strings.TrimSpace(lines[j])) {
				return strings.TrimSpace(lines[j+1])
			}
		}
	}
	return ""
}
