package factory

import (
	"context"
	"slices"
	"strconv"

	"github.com/zhuravel/magnum/internal/agents"
)

// workGate is the read of a work's Codex sessions the fake runtime answers
// WorkRefusal and WorkSessions with (setWork): a test's runtime.Runtime
// over an agents store of its own, so the read goes through the agents
// manager's gate.
type workGate interface {
	WorkRefusal(ctx context.Context, task, work int64) error
	WorkSessions(ctx context.Context, task, work int64) ([]agents.WorkSession, error)
}

// setWork makes g answer f's reads of a work's Codex sessions.
func (f *fakeRuntime) setWork(g workGate) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.gate = g
}

// workReads are the WorkRefusal calls f answered.
func (f *fakeRuntime) workReads() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.gateReads)
}

func (f *fakeRuntime) WorkRefusal(ctx context.Context, task, work int64) error {
	f.mu.Lock()
	if task != 0 {
		f.gateReads = append(f.gateReads, "task "+strconv.FormatInt(task, 10))
	} else {
		f.gateReads = append(f.gateReads, "work "+strconv.FormatInt(work, 10))
	}
	g := f.gate
	f.mu.Unlock()
	if g == nil {
		return nil
	}
	return g.WorkRefusal(ctx, task, work)
}

func (f *fakeRuntime) WorkSessions(ctx context.Context, task, work int64) ([]agents.WorkSession, error) {
	f.mu.Lock()
	g := f.gate
	f.mu.Unlock()
	if g == nil {
		return nil, nil
	}
	return g.WorkSessions(ctx, task, work)
}
