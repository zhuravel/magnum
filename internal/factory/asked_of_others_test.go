package factory

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/paths"
)

// Who a question waits on is asks.json's to say, whatever the question's
// kind: one from before the kinds and a decision can be asked of someone too.
func TestAskedOfOthersReadsWhomYouAskedNotTheKind(t *testing.T) {
	l := paths.Layout{Home: t.TempDir()}
	q := func(revision, index int, text, kind, state string) registry.Question {
		return registry.Question{Revision: revision, Index: index, Text: text, Kind: kind, State: state}
	}
	questions := []registry.Question{
		q(1, 0, "Which column?", registry.QuestionOrdinary, registry.QuestionVoided),
		q(2, 0, "Which column?", "", registry.QuestionOpen),
		q(2, 1, "Which rows?", registry.QuestionFinding, registry.QuestionOpen),
		q(2, 2, "Which name?", registry.QuestionOrdinary, registry.QuestionOpen),
		q(2, 3, "Which file?", registry.QuestionAsked, registry.QuestionAnswered),
	}
	write := func(asks string) {
		t.Helper()
		if err := os.MkdirAll(l.FactoryTaskDir(7), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(l.FactoryTaskDir(7), asksFile), []byte(asks), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	read := func() []int {
		t.Helper()
		got, err := AskedOfOthers(l, 7, 2, questions)
		if err != nil {
			t.Fatal(err)
		}
		return slices.Sorted(maps.Keys(got))
	}
	if got := read(); len(got) != 0 {
		t.Errorf("asked with no asks.json = %v, want none", got)
	}
	write(`[{"text":"Which column?"},{"text":"which rows?"},{"text":"Which file?"}]`)
	if got := read(); !slices.Equal(got, []int{0, 1}) {
		t.Errorf("asked = %v, want the open ones asks.json holds, 0 and 1", got)
	}
	write(`{`)
	if got, err := AskedOfOthers(l, 7, 2, questions); err == nil {
		t.Errorf("asked with an asks.json that does not read = %v, want an error", got)
	}
}
