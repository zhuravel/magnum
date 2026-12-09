package prstatus

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"
)

// withQA is sample with a QA result on its first two staging environments
// (the first is also the Staging field's copy of it) and none on the third.
func withQA() Status {
	s := sample()
	s.Stagings[0].QA = &StagingQA{State: QAFailed, Checks: 9, Pass: 6, Fail: 2, Blocked: 1, Bugs: 3}
	s.Stagings[1].QA = &StagingQA{State: QAWaiting}
	first := *s.Stagings[0].QA
	s.Staging = Staging{Env: s.Stagings[0].Env, State: s.Stagings[0].State, QA: &first}
	return s
}

// qa is the file's qa object of staging environment i (0 is the first of
// stagings).
func qa(t *testing.T, m map[string]any, i int) map[string]any {
	t.Helper()
	q, ok := staging(m, i)["qa"].(map[string]any)
	if !ok {
		t.Fatalf("stagings[%d] has no qa object", i)
	}
	return q
}

// A staging environment's QA result comes back as written, and a count of 0
// is left out of the file, as is the whole object of an environment without
// one.
func TestAStagingsQAResultComesBackAsWritten(t *testing.T) {
	t.Parallel()
	path := statusPath(t)
	s := withQA()
	mustWrite(t, path, s)
	got := readOK(t, path)
	want := withQA()
	want.V = Version
	want.Digest = got.Digest
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Read gave\n%+v\nwant\n%+v", got, want)
	}

	m := load(t, path)
	if got := qa(t, m, 0); len(got) != 6 || got["state"] != "failed" || got["checks"] != json.Number("9") {
		t.Errorf("the first qa object = %v, want its state and five counts", got)
	}
	if got := qa(t, m, 1); len(got) != 1 || got["state"] != "waiting" {
		t.Errorf("the second qa object = %v, want its state alone (counts of 0 are left out)", got)
	}
	if _, ok := staging(m, 2)["qa"]; ok {
		t.Error("an environment without QA wrote a qa key")
	}
	if _, ok := sub(m, "staging")["qa"]; !ok {
		t.Error("the staging field, the first environment's copy, has no qa object")
	}
}

// Counts may be left at 0 (the checks are not counted yet), and the counts
// of a state that has run no check are 0.
func TestAQAResultWithoutCountedChecksIsValid(t *testing.T) {
	t.Parallel()
	for name, q := range map[string]StagingQA{
		"only a state":              {State: QAWalking},
		"counts without the total":  {State: QAFailed, Pass: 2, Fail: 1, Bugs: 1},
		"every check passed":        {State: QAPassed, Checks: 9, Pass: 9},
		"every check accounted for": {State: QABlocked, Checks: 9, Pass: 4, Fail: 2, Blocked: 3},
		"a bug without a failure":   {State: QAAccepted, Checks: 5, Pass: 5, Bugs: 2},
	} {
		path := statusPath(t)
		s := sample()
		s.Stagings[0].QA = &q
		mustWrite(t, path, s)
		if got := readOK(t, path).Stagings[0].QA; !reflect.DeepEqual(got, &q) {
			t.Errorf("%s: qa = %+v, want %+v", name, got, q)
		}
	}
}

// Read refuses a QA state outside its words and a count the contract does
// not take, and the error names the field, never the word.
func TestReadRefusesAQAResultWithAWordOrCountOutsideTheContract(t *testing.T) {
	t.Parallel()
	const word = "nonsense-word"
	for _, tc := range []struct {
		field string
		set   func(m map[string]any)
	}{
		{"stagings[0].qa.state", func(m map[string]any) { qa(t, m, 0)["state"] = word }},
		{"stagings[0].qa.state", func(m map[string]any) { qa(t, m, 0)["state"] = "" }},
		{"stagings[0].qa.state", func(m map[string]any) { delete(qa(t, m, 0), "state") }},
		{"stagings[1].qa.state", func(m map[string]any) { qa(t, m, 1)["state"] = "PASSED" }},
		{"stagings[0].qa.checks", func(m map[string]any) { qa(t, m, 0)["checks"] = json.Number("-1") }},
		{"stagings[0].qa.pass", func(m map[string]any) { qa(t, m, 0)["pass"] = json.Number("-1") }},
		{"stagings[0].qa.fail", func(m map[string]any) { qa(t, m, 0)["fail"] = json.Number("-2") }},
		{"stagings[0].qa.blocked", func(m map[string]any) { qa(t, m, 0)["blocked"] = json.Number("-1") }},
		{"stagings[1].qa.bugs", func(m map[string]any) { qa(t, m, 1)["bugs"] = json.Number("-3") }},
		// 6 passed, 2 failed and 1 blocked of 9 checks: one more is past the total.
		{"stagings[0].qa.checks", func(m map[string]any) { qa(t, m, 0)["pass"] = json.Number("7") }},
		{"stagings[0].qa.checks", func(m map[string]any) { qa(t, m, 0)["blocked"] = json.Number("2") }},
		{"stagings[0].qa.checks", func(m map[string]any) { qa(t, m, 0)["checks"] = json.Number("8") }},
		{"stagings[0].qa.checks", func(m map[string]any) { qa(t, m, 0)["pass"] = json.Number("9223372036854775807") }},
		{"staging.qa.state", func(m map[string]any) { sub(m, "staging")["qa"].(map[string]any)["state"] = word }},
		{"staging.qa.fail", func(m map[string]any) { sub(m, "staging")["qa"].(map[string]any)["fail"] = json.Number("-1") }},
		{"qa.state", func(m map[string]any) { qa(t, m, 0)["state"] = json.Number("1") }}, // the wrong type: the decoder names it
	} {
		path := statusPath(t)
		mustWrite(t, path, withQA())
		m := load(t, path)
		tc.set(m)
		store(t, path, m, true)
		s, ok, err := Read(path)
		if !errors.Is(err, ErrInvalid) || ok || !zero(s) {
			t.Errorf("%s: Read = %v, %v; want ErrInvalid", tc.field, ok, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: the error %q does not name the field", tc.field, err)
		}
		if strings.Contains(err.Error(), word) {
			t.Errorf("%s: the error %q repeats the file's word", tc.field, err)
		}
	}
}

// Write refuses the same QA results, writes nothing and makes no folder.
func TestWriteRefusesAQAResultReadWouldRefuse(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		field string
		set   func(s *Status)
	}{
		"an unknown state":         {"stagings[1].qa.state", func(s *Status) { s.Stagings[1].QA.State = "nonsense" }},
		"a blank state":            {"stagings[0].qa.state", func(s *Status) { s.Stagings[0].QA.State = "" }},
		"a negative count":         {"stagings[0].qa.bugs", func(s *Status) { s.Stagings[0].QA.Bugs = -1 }},
		"more than planned":        {"stagings[0].qa.checks", func(s *Status) { s.Stagings[0].QA.Fail = 3 }},
		"a bad state of the first": {"staging.qa.state", func(s *Status) { s.Staging.QA = &StagingQA{State: "up"} }},
	} {
		path := statusPath(t)
		s := withQA()
		tc.set(&s)
		changed, err := Write(path, s)
		if !errors.Is(err, ErrInvalid) || changed {
			t.Errorf("%s: Write = %v, %v; want false, ErrInvalid", name, changed, err)
			continue
		}
		if !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: the error %q does not name %s", name, err, tc.field)
		}
		if _, ok, err := Read(path); ok || err != nil {
			t.Errorf("%s: a refused Write left a file (%v, %v)", name, ok, err)
		}
	}
}

// A file from before the QA field (no qa key anywhere) still reads, its QA
// results nil, and a QA result is not a version change: v stays 1.
func TestAFileFromBeforeTheQAFieldStillReads(t *testing.T) {
	t.Parallel()
	path := statusPath(t)
	mustWrite(t, path, withQA())
	m := load(t, path)
	delete(sub(m, "staging"), "qa")
	for i := range m["stagings"].([]any) {
		delete(staging(m, i), "qa")
	}
	store(t, path, m, true)
	got := readOK(t, path)
	if got.Staging.QA != nil {
		t.Errorf("staging.qa = %+v, want none", got.Staging.QA)
	}
	for i, st := range got.Stagings {
		if st.QA != nil {
			t.Errorf("stagings[%d].qa = %+v, want none", i, st.QA)
		}
	}
	if got.V != Version || Version != 1 {
		t.Errorf("v = %d, Version = %d: a new field keeps version 1", got.V, Version)
	}
}

// The digest covers the QA result: a change of its state or of one count
// is a new digest (so the file is written and the comment moves), and a
// file whose qa changed under its digest is refused.
func TestTheDigestCoversTheQAResult(t *testing.T) {
	t.Parallel()
	digestOf := func(s Status) string {
		path := statusPath(t)
		mustWrite(t, path, s)
		return readOK(t, path).Digest
	}
	base := digestOf(withQA())
	if again := digestOf(withQA()); again != base {
		t.Fatalf("the same status has digests %q and %q", base, again)
	}
	for name, change := range map[string]func(s *Status){
		"a state":        func(s *Status) { s.Stagings[0].QA.State = QAPassed },
		"a count":        func(s *Status) { s.Stagings[0].QA.Pass-- },
		"the bug count":  func(s *Status) { s.Stagings[0].QA.Bugs = 0 },
		"another env's":  func(s *Status) { s.Stagings[1].QA.State = QAWalking },
		"a result added": func(s *Status) { s.Stagings[2].QA = &StagingQA{State: QASkipped} },
		"a result gone":  func(s *Status) { s.Stagings[1].QA = nil },
	} {
		s := withQA()
		change(&s)
		if got := digestOf(s); got == base {
			t.Errorf("%s changed and the digest stayed %q", name, got)
		}
	}

	path := statusPath(t)
	mustWrite(t, path, withQA())
	m := load(t, path)
	qa(t, m, 0)["pass"] = json.Number("5")
	store(t, path, m, false)
	if s, ok, err := Read(path); !errors.Is(err, ErrDigest) || ok || !zero(s) {
		t.Errorf("a qa count changed under the digest: Read = %v, %v; want ErrDigest", ok, err)
	}
}

// An unchanged QA result is not written again: the status keeps its file
// and its time, as for every other field.
func TestAnUnchangedQAResultIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	path := statusPath(t)
	mustWrite(t, path, withQA())
	if changed, err := Write(path, withQA()); err != nil || changed {
		t.Errorf("Write of the same QA result = %v, %v; want false, nil", changed, err)
	}
	s := withQA()
	s.Stagings[0].QA.Pass, s.Stagings[0].QA.Blocked = 7, 0
	if changed, err := Write(path, s); err != nil || !changed {
		t.Errorf("Write of a changed QA count = %v, %v; want true, nil", changed, err)
	}
}
