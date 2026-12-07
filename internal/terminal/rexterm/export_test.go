package rexterm

import (
	"context"

	"github.com/zhuravel/magnum/internal/terminal"
)

// Run is one rex run as the tests' fakes answer it: what rex wrote, its
// exit status, and err when it did not run to its own exit.
type Run func(ctx context.Context, stdin []byte, args []string) (stdout, stderr []byte, exit int, err error)

// NewWithRunner is the backend of ep whose rex runs are run's.
func NewWithRunner(run Run, ep terminal.Endpoint) *Backend {
	ep.Backend = BackendRex
	return &Backend{ep: ep, run: func(ctx context.Context, stdin []byte, args []string) (output, error) {
		stdout, stderr, exit, err := run(ctx, stdin, args)
		return output{stdout: stdout, stderr: stderr, exit: exit}, err
	}}
}

// ExecRun is the runner New gives a backend, of the binary bin.
func ExecRun(bin string) Run {
	r := execRunner(bin)
	return func(ctx context.Context, stdin []byte, args []string) ([]byte, []byte, int, error) {
		out, err := r(ctx, stdin, args)
		return out.stdout, out.stderr, out.exit, err
	}
}

// The Lua scripts the backend runs with `rex do -e`.
const (
	BatchScript = batchScript
	ListScript  = listScript
	TailScript  = tailScript
)

// Env is the environment the backend runs rex in, made of environ.
func Env(environ []string) []string { return env(environ) }

// NotStarted is a runner's error for a rex that never started (err is why:
// the context ended first, or exec could not run the binary).
func NotStarted(err error) error { return notStarted(err) }

// PlainRow is a row of the vt capture as the text capture writes it.
func PlainRow(row string) string { return plainRow(row) }

// RawProcess is Rex's answer to com.superlogical.terminal.process of block
// id as it came, for the live test's log.
func RawProcess(ctx context.Context, b *Backend, id string) (string, error) {
	res, err := b.batch(ctx, blockCall(methodProcess, id))
	if err != nil {
		return "", err
	}
	if len(res.Results) == 0 {
		return "", nil
	}
	return string(res.Results[0].Result), nil
}
