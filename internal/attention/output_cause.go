package attention

import (
	"regexp"
	"strings"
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
)

// OutputCause is the line of a failed command's output that names the
// failure, whole: what Explain's cause of such an output is made of. "" for
// an output with no line but noise.
func OutputCause(output string) string { return salient(cleanLines(PlainOutput(output))) }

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
