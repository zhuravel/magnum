package engine

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"

	"github.com/zhuravel/magnum/internal/agents"
	"github.com/zhuravel/magnum/internal/attention"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// The cause line of a failed setup step (shared_setup.go), and its signature,
// by which two slots' failures are compared.

var (
	sigTempRe = regexp.MustCompile(`\b\d{8}-\d+-[0-9a-z]+\b|\btmp\.[0-9A-Za-z]+\b`)
	sigTimeRe = regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}(?:[T ]\d{2}:\d{2}(?::\d{2}(?:\.\d+)?)?(?:Z|\s?[+-]\d{2}:?\d{2})?)?|\b\d{1,2}:\d{2}:\d{2}(?:\.\d+)?\b|\b\d+(?:\.\d+)?\s?(?:ms|s|sec|secs|seconds)\b`)
	sigPathRe = regexp.MustCompile("(^|[\\s'\"`=(\\[{<,:])((?:~|\\.{1,2}|<slot>)?/[^\\s'\"`,:;)\\]}>]+)")
	sigHexRe  = regexp.MustCompile(`\b0x[0-9a-fA-F]+\b|\b[0-9a-f]{7,64}\b`)
	sigPidRe  = regexp.MustCompile(`(?i)\b(pid|process|thread)(\s*[:#=]?\s*)\d+|\[\d+\]|\b\d{5,}\b`)
	spacesRe  = regexp.MustCompile(`\s+`)

	// exitedTextRe is where execx's rendered command ends and its output begins.
	exitedTextRe = regexp.MustCompile(` exited (-?\d+): ?`)
	// renderedRe is a rendered command of a pool's script: its arguments hold
	// the pool's env values.
	renderedRe = regexp.MustCompile(`\bexec -- `)
	// namesRe finds a word of an error or of a failure, or an error's class.
	// The last line of an output without one is shown, but names no cause.
	namesRe = regexp.MustCompile(`(?i:\b(?:error|fatal|fail|fails|failed|failure|denied|not found|cannot|can't|could not|couldn't|refused|refuses|timed out|no such|unable|missing|absent|undefined|unknown|invalid|unsupported|does not|doesn't|conflict|exception|aborted|panic|killed)\b)|\b[A-Z]\w*(?:Error|NotFound|Exception|Failure|Conflict)\b`)
	// labelRe and bareRe find a line that says only that something failed: it
	// names no cause, so two such lines are no proof of one.
	labelRe = regexp.MustCompile(`(?i)^(?:(?:error|fatal|failed|failure|sh|bash|zsh|mise|rake|make(?:\[\d+\])?|gem::ext::builderror|runtimeerror|standarderror|errno::[a-z]+|\*{3})\b\s*:?\s+|(?:error|fatal)\s*:\s*|\*{3}\s*)`)
	bareRe  = regexp.MustCompile(`(?i)^(?:|error|fatal|failed|failure|unknown error|killed|terminated|aborted!?|\S+ aborted!|not found|command not found|` +
		`permission denied|access denied|operation not permitted|no such file or directory|input/output error|broken pipe|` +
		`(?:the )?(?:command|build|compilation|setup|make|task|script|process|step|install|installation|bundle|rake) (?:failed|aborted|terminated)(?:,? (?:with )?(?:exit )?(?:code|status)? ?\d+)?|` +
		`(?:exit(?:ed)?|returned)(?: with)?(?: code| status)?[: ]*\d+|\[.*\] error \d+|\d+ errors? generated|` +
		`(?:checkout|deps|setup|reset_db|release|repair) (?:failed|exited -?\d+|timed out|ended by a signal|did not run)|failed to build gem native extension|timed out.*|stopped when .* ran out|could not run: .*)[.!\s]*(?:\((?:exit|errno)[^)]*\))?$`)
)

// setupSigMax bounds a signature: a whole line, unless a command printed a
// file as one.
const setupSigMax = 2000

// setupCause is the whole line of a failed step's error that names the cause.
// A command's is a line of its stderr, never of the rendered command, whose
// arguments hold the pool's env values. With no output it is the step and the
// exit code, which names no cause (bareLine).
func setupCause(err error, step string) string {
	if exit, ok := errors.AsType[*execx.ExitError](err); ok {
		return outputCause(exit.Stderr, step, fmt.Sprint(exit.Code))
	}
	if _, ok := errors.AsType[*execx.RunError](err); ok {
		if errors.Is(err, context.DeadlineExceeded) {
			return step + " timed out"
		}
		return step + " did not run"
	}
	text := err.Error()
	if m := exitedTextRe.FindStringSubmatchIndex(text); m != nil { // an exit error somebody rendered
		return outputCause(text[m[1]:], step, text[m[2]:m[3]])
	}
	if renderedRe.MatchString(text) {
		return step + " failed"
	}
	return outputCause(text, step, "")
}

func outputCause(output, step, code string) string {
	line := strings.TrimSpace(execx.Redact(attention.OutputCause(output)))
	switch {
	case line != "":
		return line
	case code == "":
		return step + " failed"
	case strings.HasPrefix(code, "-"): // execx.Result.Signal
		return step + " ended by a signal"
	}
	return step + " exited " + code
}

// bareLine reports a line that says that something failed and not what.
func bareLine(line string) bool {
	for {
		cut := strings.TrimSpace(labelRe.ReplaceAllString(line, ""))
		if bareRe.MatchString(line) || bareRe.MatchString(cut) {
			return true
		}
		if cut == line {
			return false
		}
		line = cut
	}
}

// clipCause is a cause line as people read it.
func clipCause(line string) string {
	return textx.Clip(strings.TrimSpace(execx.Redact(line)), setupCauseRunes)
}

// setupSignature is a text without what differs between two slots that fail
// the same way: the slots' own names (longest first), the folders of paths,
// temporary names, hashes, times and process numbers. A path keeps its base
// name; versions and exit codes stay.
func setupSignature(text string, names ...string) string {
	s := text
	for _, n := range names {
		if n == "" {
			continue
		}
		// "review1" is not the start of "review12"; "db__review1" ends in it.
		s = regexp.MustCompile(regexp.QuoteMeta(n)+`(\D|$)`).ReplaceAllString(s, "<slot>$1")
	}
	s = sigTempRe.ReplaceAllString(s, "<tmp>")
	s = sigTimeRe.ReplaceAllString(s, "<time>")
	s = sigPathRe.ReplaceAllStringFunc(s, func(m string) string {
		p := sigPathRe.FindStringSubmatch(m)
		return p[1] + path.Base(p[2])
	})
	s = sigHexRe.ReplaceAllStringFunc(s, func(h string) string {
		if !strings.ContainsAny(h, "0123456789") {
			return h // a word in a-f
		}
		return "<id>"
	})
	s = sigPidRe.ReplaceAllString(s, "<n>")
	return strings.TrimSpace(spacesRe.ReplaceAllString(s, " "))
}

// slotSignature is the signature of a whole cause line of sl, "" when it
// names no cause.
func slotSignature(cause string, sl store.Slot) string {
	if bareLine(cause) || !namesRe.MatchString(cause) {
		return ""
	}
	sig := []rune(setupSignature(cause, sl.Path, sl.Name, slots.SlotDBSlug(sl)))
	return string(sig[:min(len(sig), setupSigMax)]) // no mark of the cut: a stored error is searched for it (heldError)
}

// notSetups reports an error that says nothing of the pool's setup: a guard's
// refusal, a person, a lost race, the disk, a known failure of the network or
// the machine (infraCause), or the break of a slot whose rounds' schema
// resets failed, each recorded by its own round.
func notSetups(err error) bool {
	return serversFault(err) || diskFull(err) || errors.Is(err, context.Canceled) || infraCause(err) != "" ||
		(errors.Is(err, slots.ErrBroken) && strings.Contains(err.Error(), " schema reset failed in "))
}

// serversFault reports the ones of them that no PR's code can cause. A full
// disk is none, nor is the network: the build of a PR may fill the one, and
// name a server that is not there.
func serversFault(err error) bool {
	_, hold := slots.AsHold(err)
	return hold || errors.Is(err, store.ErrConflict) || errors.Is(err, slots.ErrLowDisk) || errors.Is(err, agents.ErrHumanActive) || errors.Is(err, agents.ErrBusy)
}

// diskFull reports a command that found no room on the disk, in the words of
// the C library or of Node.
func diskFull(err error) bool {
	msg := err.Error()
	return strings.Contains(msg, "No space left on device") || strings.Contains(msg, "no space left on device") || strings.Contains(msg, "ENOSPC")
}

// fetchFailed reports a failure to fetch from GitHub, which every slot meets
// alike.
func fetchFailed(err error) bool {
	return strings.Contains(err.Error(), "gitx: fetch ") || attention.Explain(attention.KindFailed, err.Error(), "").Stage == attention.StageFetch
}
