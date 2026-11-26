package fixwork

// The pure tests of the look's lift and pushback, moved here from
// internal/engine's fix_open_lift_test.go with the factory's port of the
// look's needs you, under their names (DECISIONS "The factory's look
// raises and lifts its needs you by request"): they call only fixwork's
// code.

import (
	"maps"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/zhuravel/magnum/internal/github"
)

// changeRequest is rev-ann's change request on PR #2, at at.
func changeRequest(id int64, at time.Time) github.Review {
	return github.Review{DatabaseID: id, State: "CHANGES_REQUESTED", Body: "Drop the flag for every model", URL: prPage + "#pullrequestreview-" + itoa(id),
		SubmittedAt: at, AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}
}

// An approval accepts its reviewer's items made before it: a thread, a
// review body, a thread a fixer resolved. Never one whose comment the
// approval itself holds (approve with comments: a new ask), nor another
// reviewer's, nor one whose latest word came after it: the reviewer's
// reply in their thread, a review body edited since. A change request
// after it takes it back; a review that only comments leaves it standing.
func TestAnApprovalAcceptsTheReviewersEarlierItemsOnly(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	old := extThread(100, "a.rb", 1, at, "Why?", "rev-ann")
	old.Comments[0].ReviewID = 1
	inApproval := extThread(200, "b.rb", 2, at.Add(50*time.Minute), "Nit", "rev-ann") // written while the review was pending
	inApproval.Comments[0].ReviewID = 2
	alices := extThread(300, "c.rb", 3, at, "And this?", "alice")
	resolved := extThread(400, "d.rb", 4, at, "Rename it", "rev-ann")
	resolved.Resolved, resolved.ResolvedBy = true, "talkable[bot]"
	repliedSince := extThread(500, "e.rb", 5, at, "Why twice?", "rev-ann", "rev-ann")
	repliedSince.Comments[1].CreatedAt = at.Add(2 * time.Hour) // her reply after the approval
	body := changeRequest(1, at)
	approve := github.Review{DatabaseID: 2, State: "APPROVED", SubmittedAt: at.Add(time.Hour), AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}
	editedSince := github.Review{DatabaseID: 4, State: "COMMENTED", Body: "Also log it", URL: prPage + "#pullrequestreview-4", SubmittedAt: at,
		EditedAt: at.Add(2 * time.Hour), AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"}
	in := ExternalInput{Threads: []github.Thread{old, inApproval, alices, resolved, repliedSince}, Reviews: []github.Review{body, approve, editedSince},
		CommentsComplete: true, Author: "zhuravel", Own: []string{"talkable[bot]"}, Resolvers: []string{"talkable[bot]"}}
	accepted := func() map[string]bool {
		out := map[string]bool{}
		for _, it := range OthersItemsOf(LookReadOf(in), QuietRules{}) {
			out[it.Key] = it.Accepted
		}
		return out
	}
	edited := "remark:4@" + strconv.FormatInt(at.Add(2*time.Hour).Unix(), 10)
	want := map[string]bool{ThreadKey(100, 100): true, ThreadKey(200, 200): false, ThreadKey(300, 300): false, ThreadKey(400, 400): true,
		ThreadKey(500, 501): false, "remark:1": true, edited: false}
	if got := accepted(); !maps.Equal(got, want) {
		t.Errorf("accepted = %v, want %v", got, want)
	}
	in.Reviews = append(in.Reviews, github.Review{DatabaseID: 3, State: "COMMENTED", Body: "One more thing", SubmittedAt: at.Add(2 * time.Hour),
		AuthorLogin: "rev-ann", AuthorType: "User", AuthorAssociation: "MEMBER"})
	if got := accepted(); !got[ThreadKey(100, 100)] || !got["remark:1"] || got["remark:3"] {
		t.Errorf("after a comment review: accepted = %v, want the approval standing, and the new remark open", got)
	}
	in.Reviews[3].State = "CHANGES_REQUESTED"
	for key, ok := range accepted() {
		if ok {
			t.Errorf("%s accepted after a later change request", key)
		}
	}
}

// A change request a reviewer makes after one of their items waited for
// you (Waited) waits for you too: no work, a need. One they made before
// the look saw their item wait is work, as their plain comment and another
// reviewer's change request are. The look records a reviewer, with the
// time, the first time one of their person's items waits for you.
func TestAChangeRequestWaitsForYouOnceTheReviewersItemWaited(t *testing.T) {
	pushback := Item{Key: "remark:9002", Class: ClassPerson, Kind: ItemReview, URL: prPage + "#pullrequestreview-9002", By: "Rev-Ann", ChangesAt: openNow.Add(-time.Minute)}
	earlier := Item{Key: "remark:9001", Class: ClassPerson, Kind: ItemReview, URL: prPage + "#pullrequestreview-9001", By: "rev-ann", ChangesAt: openNow.Add(-2 * time.Hour)}
	comment := Item{Key: "remark:802", Class: ClassPerson, Kind: ItemComment, URL: prPage + "#issuecomment-802", By: "rev-ann"}
	alices := Item{Key: "remark:9003", Class: ClassPerson, Kind: ItemReview, URL: prPage + "#pullrequestreview-9003", By: "alice", ChangesAt: openNow.Add(-time.Minute)}
	f := idleFacts()
	f.Items = []Item{pushback, earlier, comment, alices}
	f.Ledger.NoteWaited([]Item{
		{Key: "thread:100@100", Class: ClassPerson, Kind: ItemThread, By: "rev-ann"},
		{Key: "thread:200@200", Class: ClassBot, Kind: ItemThread, By: "lint-bot[bot]"},
		{Key: "rthread:300", Class: ClassMagnum, Kind: ItemFinding},
	}, openNow.Add(-time.Hour))
	f.Ledger.NoteWaited([]Item{{Key: "thread:100@101", Class: ClassPerson, Kind: ItemThread, By: "rev-ann"}}, openNow)
	if want := map[string]time.Time{"rev-ann": openNow.Add(-time.Hour)}; !maps.Equal(f.Ledger.Waited, want) {
		t.Errorf("waited = %v, want %v", f.Ledger.Waited, want)
	}
	v, work, needs := DecideOpen(f)
	if got := itemKeys(work); len(needs) != 1 || needs[0].Key != pushback.Key || !slices.Equal(got, itemKeys([]Item{earlier, comment, alices})) {
		t.Errorf("work %v, needs %v; want rev-ann's later change request waiting, her earlier one, her comment and alice's change request as work", work, needs)
	}
	wantVerdict(t, v, OpenFixing, "1 item waits for you: 1 review body of a person")
}

// A loop the look starts carries a pushback key per reviewer of Waited
// beside the keys of what waits (LoopWaits), and each cycle's file marks
// that reviewer's change requests made after the key's time waiting: not
// one made before, not their comment review, not another reviewer's.
func TestAPushbackKeyMarksTheReviewersLaterChangeRequestsWaiting(t *testing.T) {
	since := time.Date(2026, 11, 10, 9, 0, 0, 123, time.UTC)
	l := Ledger{Waited: map[string]time.Time{"rev-ann": since}}
	handed := personThread(4100)
	keys := l.LoopWaits(nil, []Item{handed})
	if want := []string{handed.Key, "changes:rev-ann@" + strconv.FormatInt(since.UnixNano(), 10)}; !slices.Equal(keys, want) {
		t.Errorf("loop waits = %v, want %v", keys, want)
	}
	before, after, comment, alices := changeRequest(1, since.Add(-time.Second)), changeRequest(2, since.Add(time.Nanosecond)), changeRequest(3, since.Add(time.Minute)),
		changeRequest(4, since.Add(time.Minute))
	comment.State, alices.AuthorLogin = "COMMENTED", "alice"
	x, _ := ExternalOf(ExternalInput{Reviews: []github.Review{before, after, comment, alices}, CommentsComplete: true, Author: "zhuravel"})
	waits := map[int64]bool{}
	for _, r := range x.Waiting(keys).Conversation {
		waits[r.ID] = r.Waits
	}
	if want := map[int64]bool{1: false, 2: true, 3: false, 4: false}; !maps.Equal(waits, want) {
		t.Errorf("waits = %v, want %v", waits, want)
	}
	if got := PushbacksOf([]string{"changes:", "changes:@1", "changes:rev-ann@x", "remark:9"}); got != nil {
		t.Errorf("pushbacks of malformed keys = %v, want none", got)
	}
}

// A ledger that Resolves (the factory's: its fixers resolve people's
// reviews) keeps no change request waiting by pushback, whatever Waited
// holds: the reviewer's later change request is work, no hand-off seeds and
// no need notes a waited reviewer, a loop's waits (LoopWaits, LastReadWaits)
// hold no pushback key, and WaitKeys drops the ones a loop's record kept, so
// no cycle's file marks the change request. What still waits for you is the
// same as in a ledger of magnum's: an item a loop was handed, a thread a
// fixer resolved and one the fixer answered twice whose reviewer answered
// again (the stalemate's bound). Mutant: pushback without the switch.
func TestALedgerThatResolvesHoldsNoChangeRequestByPushback(t *testing.T) {
	since := openNow.Add(-time.Hour)
	later := Item{Key: "remark:9002", Class: ClassPerson, Kind: ItemReview, URL: prPage + "#pullrequestreview-9002", By: "rev-ann", ChangesAt: openNow.Add(-time.Minute)}
	handed := personThread(4100)
	handed.By = "rev-ann"
	resolved, twice := personThread(4200), personThread(4300)
	resolved.Resolved, twice.FixerReplies = true, 2
	key := "changes:rev-ann@" + strconv.FormatInt(since.UnixNano(), 10)
	f := idleFacts()
	f.Items = []Item{later, handed, resolved, twice}
	f.Ledger.Resolves = true
	f.Ledger.Waited = map[string]time.Time{"rev-ann": since} // an earlier build's memory
	f.Ledger.Handed = map[string]time.Time{handed.Key: since}
	work, needs := SortOpen(f.Items, f.Ledger)
	if !slices.Equal(itemKeys(work), []string{later.Key}) || !slices.Equal(itemKeys(needs), itemKeys([]Item{handed, resolved, twice})) {
		t.Errorf("work %v, needs %v; want the change request as work, the handed, resolved and twice-answered threads waiting", itemKeys(work),
			itemKeys(needs))
	}
	l := Ledger{Resolves: true, Handed: map[string]time.Time{handed.Key: since}}
	l.SeedWaited([]Item{handed})
	l.NoteWaited([]Item{handed, resolved}, openNow)
	if len(l.Waited) != 0 {
		t.Errorf("waited = %v after a seed and a note, want none", l.Waited)
	}
	l.Waited = map[string]time.Time{"rev-ann": since}
	l.Read.Others = []Item{later, handed}
	if keys := l.LoopWaits(f.Items, []Item{handed}); !slices.Equal(keys, []string{handed.Key}) {
		t.Errorf("loop waits = %v, want the handed thread's key alone", keys)
	}
	if keys := l.LastReadWaits(); !slices.Equal(keys, []string{handed.Key}) {
		t.Errorf("last read waits = %v, want the handed thread's key alone", keys)
	}
	kept := []string{handed.Key, key}
	if got := l.WaitKeys(kept); !slices.Equal(got, []string{handed.Key}) || len(kept) != 2 {
		t.Errorf("wait keys = %v (of %v), want the pushback key dropped from a copy", got, kept)
	}
	if got := (Ledger{}).WaitKeys(kept); !slices.Equal(got, kept) {
		t.Errorf("a ledger of magnum's: wait keys = %v, want %v as they are", got, kept)
	}
}

// A ledger's clone shares nothing with it: the factory's look changes its
// step's ledger in place (a prune, a seed, a request's answer, an alert)
// and compares it with the one it read before it writes, so a change made
// in a shared map, slice or request would be in both, and never written.
func TestALedgersCloneSharesNothingWithIt(t *testing.T) {
	at := time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)
	l := Ledger{Handed: map[string]time.Time{"a": at}, Waited: map[string]time.Time{"rev-ann": at}, Alerted: map[string]time.Time{"x": at},
		Reviews: []string{"review:r1"}, FixerHeads: []string{fixHead}, Raised: []string{"a", "b"}, Starts: []time.Time{at, at.Add(time.Hour)},
		Read: LedgerRead{Cut: []string{"c"}, Others: []Item{{Key: "a"}}, Mine: []MagnumThread{{RootID: 1}}}, Conflict: LedgerConflict{Paths: []string{"p"}},
		Asked: &LookAsk{Keys: []string{"a"}, Why: "fix: 1 item the fixer left needs you: x"}}
	c := l.Clone()
	delete(c.Handed, "a")
	c.Waited["alice"], c.Alerted["y"] = at, at
	c.Reviews[0], c.FixerHeads[0], c.Starts[0] = "review:r2", fixPushed, at.Add(-time.Hour)
	c.Raised = slices.DeleteFunc(c.Raised, func(k string) bool { return k == "a" })
	c.Read.Cut[0], c.Read.Others[0].Key, c.Read.Mine[0].RootID, c.Conflict.Paths[0] = "d", "b", 2, "q"
	c.Asked.Refused, c.Asked.Keys[0] = "no", "z"
	switch {
	case len(l.Handed) != 1 || len(l.Waited) != 1 || len(l.Alerted) != 1:
		t.Errorf("the clone's maps are the ledger's: %v %v %v", l.Handed, l.Waited, l.Alerted)
	case l.Reviews[0] != "review:r1" || l.FixerHeads[0] != fixHead || !l.Starts[0].Equal(at) || !slices.Equal(l.Raised, []string{"a", "b"}):
		t.Errorf("the clone's slices are the ledger's: %v %v %v %v", l.Reviews, l.FixerHeads, l.Starts, l.Raised)
	case l.Read.Cut[0] != "c" || l.Read.Others[0].Key != "a" || l.Read.Mine[0].RootID != 1 || l.Conflict.Paths[0] != "p":
		t.Errorf("the clone's read is the ledger's: %+v %+v", l.Read, l.Conflict)
	case l.Asked.Refused != "" || l.Asked.Keys[0] != "a":
		t.Errorf("the clone's request is the ledger's: %+v", l.Asked)
	}
}

// A ledger's clone shares the backing of none of its fields, walked by
// reflection: every map, slice and pointer field, in nested structs, a
// slice's elements, a map's values and a pointer's target too, is filled
// first, so a shared one cannot hide as nil, and the clone's must be its
// own. A map, slice or pointer field a later branch adds to Ledger fails
// here until Clone copies it (TestALedgersCloneSharesNothingWithIt names
// today's fields by hand).
func TestALedgersCloneSharesTheBackingOfNoField(t *testing.T) {
	var l Ledger
	fillRefs(t, "Ledger", reflect.ValueOf(&l).Elem())
	if n := sharedRefs(t, "Ledger", reflect.ValueOf(l), reflect.ValueOf(l.Clone())); n == 0 {
		t.Fatal("no map, slice or pointer field was walked")
	}
}

// fillRefs makes every map, slice and pointer in v non-nil, with one
// element (a map one entry), recursively; a time.Time is a value. A field
// it cannot fill (unexported, an interface, a channel or a func) fails t.
func fillRefs(t *testing.T, path string, v reflect.Value) {
	t.Helper()
	switch v.Kind() {
	case reflect.Struct:
		if v.Type() == reflect.TypeFor[time.Time]() {
			return
		}
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if !f.IsExported() {
				t.Errorf("%s.%s is unexported: this test cannot fill it", path, f.Name)
				continue
			}
			fillRefs(t, path+"."+f.Name, v.Field(i))
		}
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
		fillRefs(t, path, v.Elem())
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1))
		fillRefs(t, path+"[0]", v.Index(0))
	case reflect.Map:
		k, e := reflect.New(v.Type().Key()).Elem(), reflect.New(v.Type().Elem()).Elem()
		fillRefs(t, path+"[key]", k)
		fillRefs(t, path+"[value]", e)
		v.Set(reflect.MakeMap(v.Type()))
		v.SetMapIndex(k, e)
	case reflect.Array:
		for i := range v.Len() {
			fillRefs(t, path+"["+strconv.Itoa(i)+"]", v.Index(i))
		}
	case reflect.Interface, reflect.Chan, reflect.Func, reflect.UnsafePointer:
		t.Errorf("%s is a %s: this test cannot fill it", path, v.Kind())
	}
}

// sharedRefs fails t for each map, slice or pointer in a, the ledger,
// whose backing b, its clone, shares, walked as fillRefs fills them; it
// returns how many it compared.
func sharedRefs(t *testing.T, path string, a, b reflect.Value) int {
	t.Helper()
	n := 0
	switch a.Kind() {
	case reflect.Struct:
		if a.Type() == reflect.TypeFor[time.Time]() {
			return 0
		}
		for i := range a.NumField() {
			n += sharedRefs(t, path+"."+a.Type().Field(i).Name, a.Field(i), b.Field(i))
		}
	case reflect.Pointer, reflect.Slice, reflect.Map:
		n++
		if !a.IsNil() && a.Pointer() == b.Pointer() {
			t.Errorf("%s: the clone shares it with the ledger", path)
			return n
		}
		switch a.Kind() {
		case reflect.Pointer:
			if !a.IsNil() && !b.IsNil() {
				n += sharedRefs(t, path, a.Elem(), b.Elem())
			}
		case reflect.Slice:
			for i := range min(a.Len(), b.Len()) {
				n += sharedRefs(t, path+"["+strconv.Itoa(i)+"]", a.Index(i), b.Index(i))
			}
		default:
			for _, k := range a.MapKeys() {
				if bv := b.MapIndex(k); bv.IsValid() {
					n += sharedRefs(t, path+"[key]", a.MapIndex(k), bv)
				}
			}
		}
	case reflect.Array:
		for i := range a.Len() {
			n += sharedRefs(t, path+"["+strconv.Itoa(i)+"]", a.Index(i), b.Index(i))
		}
	}
	return n
}
