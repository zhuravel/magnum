package factory

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/factory/registry"
	"github.com/zhuravel/magnum/internal/waits"
)

// Each declared because names its class, read back exactly from its words:
// the table below is the truth each move to you claims, so a because that
// moves into another class fails here, not on the screen. Every declared
// because is in it, its words are its own (no two share them), and its
// class is one of the table's that waits on you.
func TestEveryBecauseHasItsClass(t *testing.T) {
	want := map[string]waits.Class{
		"questions wait for your answers":                      waits.ClassQuestions,
		"the ready card":                                       waits.ClassReadyCard,
		"an agent shows a dialog the factory does not answer":  waits.ClassAgentDialog,
		"an agent is stuck":                                    waits.ClassAgentStuck,
		"an agent's file is not valid after its nudge":         waits.ClassAgentFile,
		"the factory cannot read an agent's questions":         waits.ClassAgentFile,
		"the writer did not merge the base":                    waits.ClassBaseMerge,
		"the factory could not quit the task's Codex sessions": waits.ClassStageFailed,
		"the Codex sessions' quit waits past human_cooldown":   waits.ClassTaskYours,
		"a prompt's delivery is unknown":                       waits.ClassUnknown,
		"a prompt you let go is not watched":                   waits.ClassLetGo,
		"an agents stage stopped":                              waits.ClassTaskYours,
		"a stage that keeps failing":                           waits.ClassStageFailed,
		"the publish keeps failing":                            waits.ClassStageFailed,
		"the factory's checks keep failing to run":             waits.ClassChecksFailed,
		"a check's failure is yours":                           waits.ClassTaskYours,
		"GitHub does not answer":                               waits.ClassGitHubDown,
		"a check left changes for you":                         waits.ClassLeftChanges,
		"a base run left changes the factory did not make":     waits.ClassLeftChanges,
		"changes a check left stay in the copy":                waits.ClassLeftChanges,
		"a round of the local review left changes":             waits.ClassLeftChanges,
		"the copy is not as the stage needs it":                waits.ClassCopyState,
		"a file of yours is in the way of the branch":          waits.ClassCopyState,
		"the config lacks what the step needs":                 waits.ClassSetup,
		"no gh identity to open the PR as":                     waits.ClassSetup,
		"macOS denies the factory the copy's volume":           waits.ClassSetup,
		"a check's key or command cannot run":                  waits.ClassSetup,
		"the branch or the card changed after your push":       waits.ClassBranchMoved,
		"the PR is not the one you approved":                   waits.ClassPRDiffers,
		"a step before the stage did not pass":                 waits.ClassStepMissing,
		"the writer could not merge the base":                  waits.ClassBaseMerge,
		"the task below is not pushed or lacks a base commit":  waits.ClassStackOrder,
		"the stack's base check cannot be made":                waits.ClassTaskYours,
		"the issue's tracker is off":                           waits.ClassTracker,
		"the issue's tracker refused the key":                  waits.ClassTracker,
		"the issue's tracker did not answer":                   waits.ClassTracker,
		"its tracker is read no more":                          waits.ClassTracker,
		"no login for the branch":                              waits.ClassNoLogin,
		"its key has a task":                                   waits.ClassKeyTaken,
		"a claim's switch was refused":                         waits.ClassClaimRefused,
		"a data file failed":                                   waits.ClassTaskYours,
		"the factory's code panicked twice":                    waits.ClassFailedTwice,
		"its PR closed without a merge":                        waits.ClassClosed,
		"QA could not judge the change":                        waits.ClassQA,
		"QA could not run":                                     waits.ClassQA,
		"QA stopped for you":                                   waits.ClassQA,
		"the writer declined QA's defects":                     waits.ClassQADefects,
		"QA's defects outlasted the writer's fix turns":        waits.ClassQADefects,
		"QA's fix loop stopped for you":                        waits.ClassQADefects,
		"the local review cannot run":                          waits.ClassReviewFailed,
		"the local review did not finish":                      waits.ClassReviewFailed,
		"the local review went without a reviewer twice":       waits.ClassReviewFailed,
		"the local review's cap":                               waits.ClassReviewStop,
		"the local review's round limit":                       waits.ClassReviewStop,
		"you ended the local review":                           waits.ClassReviewStop,
		"the local review stopped for you":                     waits.ClassReviewStop,
		"your accept left the local review's stop unsafe":      waits.ClassReviewStop,
	}
	seen := map[string]bool{}
	for _, b := range becauses {
		switch c, ok := want[b.words]; {
		case seen[b.words]:
			t.Errorf("two becauses say %q", b.words)
		case !ok:
			t.Errorf("%q (%s) is not in the table of becauses", b.words, b.class)
		case b.class != c || operatorClass(b.words) != c:
			t.Errorf("%q: class %s, read back as %s, want %s", b.words, b.class, operatorClass(b.words), c)
		}
		seen[b.words] = true
		if waits.Info(b.class).Actor != waits.ActorYou {
			t.Errorf("%q: class %s does not wait on you", b.words, b.class)
		}
	}
	for words := range want {
		if !seen[words] {
			t.Errorf("%q: no declared because says it", words)
		}
	}
	for _, old := range []string{"an agent needs you", "", "a cause of a later build"} {
		if got := operatorClass(old); got != waits.ClassTaskYours {
			t.Errorf("words no because declares, %q, read as %s, not the generic class", old, got)
		}
	}
}

// A role whose turn was a prompt you let go waits on you as a let-go turn
// (whose file or commit the factory cannot see coming, and never nudged),
// never as a file not valid after its nudge; a change the factory's checks
// refused at its head keeps its own because, the base the writer did not
// merge too.
func TestALetGoTurnsProblemIsTheLetGosUnlessTheChecksRefusedItsChange(t *testing.T) {
	for _, tc := range []struct {
		name string
		p    endProblem
		want because
	}{
		{"its file not written since", endProblem{file: "findings-fx-repro.md", why: "written before the prompt you let go (10:04:05)"},
			becauseLetGo},
		{"no commit since", endProblem{file: proofFile, why: "no commit on PR-12423-fix and no proof.json since the prompt you let go"},
			becauseLetGo},
		{"its file not valid", endProblem{file: "findings-fx-repro.md", why: "empty"}, becauseLetGo},
		{"a change the checks refused", endProblem{file: "the branch", change: true, why: "rspec failed"}, becauseStageStopped},
		{"the base not merged", endProblem{file: "the branch", change: true, merge: "master", why: "master is not in the branch"},
			becauseMergeUndone},
	} {
		if got := letGoBecause(&tc.p); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got.words, tc.want.words)
		}
	}
}

// classOnYou is the class the screen reads for task id on you: the class
// of the because that moved it there (onYouClass of its spans). The tests
// of each family of moves to you check it, so a move that passes another
// declared because fails there.
func (h *harness) classOnYou(id int64) waits.Class {
	h.t.Helper()
	spans, err := h.reg.Spans(h.ctx, id)
	if err != nil {
		h.t.Fatal(err)
	}
	return onYouClass(spans)
}

// movedBy fails the test unless task id is on you with the class of
// because b.
func (h *harness) movedBy(id int64, b because) {
	h.t.Helper()
	if got := h.classOnYou(id); got != b.class {
		h.t.Errorf("task %d is on you as %s, want %s (%q)", id, got, b.class, b.words)
	}
}

// A task on you keeps the class of the because that moved it there: a
// later span of the same run on you with words no because declares (a
// stay that marks Codex never, a wait set by a hold) leaves it, and a run
// with no declared words in it reads as the generic class. A span off you
// ends the run, so a cause of an earlier stop on you is never read.
func TestATaskOnYouKeepsTheClassOfTheBecauseThatMovedIt(t *testing.T) {
	on := func(reason string) registry.Span { return registry.Span{OnYou: true, Reason: reason} }
	off := registry.Span{Reason: "your answers"}
	for _, tc := range []struct {
		name  string
		spans []registry.Span
		want  waits.Class
	}{
		{"moved", []registry.Span{off, on(becauseCheckLeft.words)}, waits.ClassLeftChanges},
		{"a stay after", []registry.Span{on(becauseCheckLeft.words), on("a Codex refusal")}, waits.ClassLeftChanges},
		{"a wait set after", []registry.Span{on(becauseCopyState.words), on("")}, waits.ClassCopyState},
		{"moved again", []registry.Span{on(becauseCheckLeft.words), on(becauseGitHubDown.words)}, waits.ClassGitHubDown},
		{"an older build's words", []registry.Span{on("an agent needs you")}, waits.ClassTaskYours},
		{"an earlier stop", []registry.Span{on(becauseCheckLeft.words), off, on("a Codex refusal")}, waits.ClassTaskYours},
		{"none", nil, waits.ClassTaskYours},
	} {
		if got := onYouClass(tc.spans); got != tc.want {
			t.Errorf("%s: class %s, want %s", tc.name, got, tc.want)
		}
	}
}

// The moves to you that set the wait themselves, the calls that move a task
// to you and the values that carry a because pass only a because declared
// in because.go (a package var, or what a func there returns), passed on
// through a parameter, a field or a local that holds one: no move builds
// its own words, so the screen's exact lookup never meets words it cannot
// place. The moves are found by type, every func of the package with a
// because parameter (so a new wrapper is checked as soon as it is
// written), and so are the fields that hold one. Every declared because
// is in becauses; nothing outside because.go declares a because, even at
// the package level, or takes a move to you as a value (a method value
// would pass its because past the check), and nothing outside because.go
// sets a wait on you (toYou does).
func TestEveryMoveToYouPassesADeclaredBecause(t *testing.T) {
	fset, files := packageFiles(t)
	vars, funcs, listed := declaredBecauses(t, files["because.go"])
	if missing := slices.DeleteFunc(slices.Sorted(maps.Keys(vars)), func(n string) bool { return listed[n] }); len(missing) > 0 {
		t.Errorf("declared becauses not in becauses: %q", missing)
	}
	c := becauseChecker{vars: vars, funcs: funcs, moves: becauseParams(t, files), fields: becauseFieldsOf(files), fset: fset}
	for _, name := range []string{"toOperator", "stopForYou", "stopWith", "raiseStop", "moveForStop", "qaFixStopForYou", "stopOnFindings",
		"operatorProblem", "toYou"} {
		if _, ok := c.moves[name]; !ok {
			t.Errorf("%s takes no because: the check no longer finds the moves to you by their parameter's type", name)
		}
	}
	for _, name := range []string{"needsYou", "endProblem", "stageRole"} {
		if len(c.fields[name]) == 0 {
			t.Errorf("%s holds no because: the check no longer finds the fields that hold one by their type", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		if name != "because.go" {
			c.file(files[name])
		}
	}
	for _, e := range c.errs {
		t.Error(e)
	}
	if c.calls < 40 {
		t.Errorf("the check saw %d moves to you, fewer than the package holds: does it still find them?", c.calls)
	}
}

// The check fails what would pass a because past it: a because declared
// outside because.go (a package var, a literal, typed or not), and a move
// to you taken as a value, a method value or a func value, which a call
// through it would pass any because to.
func TestTheBecauseCheckFailsABecauseDeclaredElsewhereOrAMoveTakenAsAValue(t *testing.T) {
	fset, files := packageFiles(t)
	vars, funcs, _ := declaredBecauses(t, files["because.go"])
	for _, tc := range []struct{ name, src, fails string }{
		{"a package var", `package factory
var mine = because{waits.ClassMergePast, "a merge past the block"}
func (e *Engine) heal(ctx context.Context, t registry.Task) error { return e.toOperator(ctx, t, "merge it", mine) }`,
			"a because built outside because.go"},
		{"a typed package var", `package factory
var mine because
func (e *Engine) heal(ctx context.Context, t registry.Task) error { return e.toOperator(ctx, t, "merge it", mine) }`,
			"a because declared outside because.go"},
		{"a method value", `package factory
func (e *Engine) heal(ctx context.Context, t registry.Task) error {
	move := e.toOperator
	return move(ctx, t, "merge it", becauseStageFailing)
}`, "toOperator taken as a value"},
		{"a func value", `package factory
func (e *Engine) heal(u *registry.TaskUpdate) {
	set := toYou
	set(u, "merge it", becauseStageFailing)
}`, "toYou taken as a value"},
		{"a new wrapper", `package factory
func (e *Engine) moveAlong(ctx context.Context, t registry.Task, b because) error { return e.toOperator(ctx, t, "merge it", b) }
func (e *Engine) heal(ctx context.Context, t registry.Task, w because) error { return e.moveAlong(ctx, t, because{}) }`,
			"the because of moveAlong is not a declared because"},
		{"a new field", `package factory
type healing struct{ by because }
func (e *Engine) heal(ctx context.Context, t registry.Task, h healing) error {
	h.by = e.mine()
	return e.toOperator(ctx, t, "merge it", h.by)
}`, "an assignment to by is not a declared because"},
	} {
		f, err := parser.ParseFile(fset, tc.name+".go", tc.src, 0)
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		with := maps.Clone(files)
		with["heal_extra.go"] = f
		c := becauseChecker{vars: vars, funcs: funcs, moves: becauseParams(t, with), fields: becauseFieldsOf(with), fset: fset}
		c.file(f)
		if !slices.ContainsFunc(c.errs, func(e string) bool { return strings.Contains(e, tc.fails) }) {
			t.Errorf("%s: the check says %q, want %q", tc.name, c.errs, tc.fails)
		}
	}
}

// packageFiles are the package's files but its tests, parsed, by name.
func packageFiles(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	files := map[string]*ast.File{}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, ent := range entries {
		name := ent.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, filepath.Join(".", name), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	return fset, files
}

// becauseParams are the funcs of files with a parameter of type because,
// by name, with that parameter's index: the moves to you, and whatever
// passes a because on to one.
func becauseParams(t *testing.T, files map[string]*ast.File) map[string]int {
	t.Helper()
	moves := map[string]int{}
	for _, f := range files {
		for _, d := range f.Decls {
			fn, ok := d.(*ast.FuncDecl)
			if !ok {
				continue
			}
			i := 0
			for _, p := range fn.Type.Params.List {
				names := max(len(p.Names), 1)
				if id, ok := p.Type.(*ast.Ident); ok && id.Name == "because" {
					if j, seen := moves[fn.Name.Name]; seen && j != i {
						t.Fatalf("two funcs %s take their because at %d and %d: the check reads a call by its name", fn.Name.Name, j, i)
					}
					moves[fn.Name.Name] = i
				}
				i += names
			}
		}
	}
	return moves
}

// becauseFieldsOf are the fields of type because of the struct types of
// files, by type, with their positions.
func becauseFieldsOf(files map[string]*ast.File) map[string]map[string]int {
	fields := map[string]map[string]int{}
	for _, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			ts, ok := n.(*ast.TypeSpec)
			if !ok {
				return true
			}
			st, ok := ts.Type.(*ast.StructType)
			if !ok {
				return true
			}
			i := 0
			for _, fl := range st.Fields.List {
				if id, ok := fl.Type.(*ast.Ident); ok && id.Name == "because" {
					for k, n := range fl.Names {
						if fields[ts.Name.Name] == nil {
							fields[ts.Name.Name] = map[string]int{}
						}
						fields[ts.Name.Name][n.Name] = i + k
					}
				}
				i += max(len(fl.Names), 1)
			}
			return true
		})
	}
	return fields
}

// declaredBecauses are because.go's package vars of type because (vars),
// its funcs that return one (funcs), and the names becauses lists.
func declaredBecauses(t *testing.T, f *ast.File) (vars, funcs, listed map[string]bool) {
	t.Helper()
	vars, funcs, listed = map[string]bool{}, map[string]bool{}, map[string]bool{}
	if f == nil {
		t.Fatal("no because.go")
	}
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				vs, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range vs.Names {
					if v, ok := valueAt(vs, i).(*ast.CompositeLit); ok {
						declaredValue(n.Name, v, vars, listed)
					}
				}
			}
		case *ast.FuncDecl:
			if r := d.Type.Results; r != nil && len(r.List) == 1 {
				if id, ok := r.List[0].Type.(*ast.Ident); ok && id.Name == "because" {
					funcs[d.Name.Name] = true
				}
			}
		}
	}
	if len(vars) < 40 || len(funcs) == 0 {
		t.Fatalf("because.go declares %d becauses and %d funcs: the parse is wrong", len(vars), len(funcs))
	}
	return vars, funcs, listed
}

// valueAt is the value of vs's i-th name, nil when it has none.
func valueAt(vs *ast.ValueSpec, i int) ast.Expr {
	if i >= len(vs.Values) {
		return nil
	}
	return vs.Values[i]
}

// declaredValue records package var name of value v: a because (vars), or
// the list becauses and the names it lists (listed).
func declaredValue(name string, v *ast.CompositeLit, vars, listed map[string]bool) {
	if id, ok := v.Type.(*ast.Ident); ok && id.Name == "because" {
		vars[name] = true
	}
	if _, ok := v.Type.(*ast.ArrayType); !ok || name != "becauses" {
		return
	}
	for _, el := range v.Elts {
		if id, ok := el.(*ast.Ident); ok {
			listed[id.Name] = true
		}
	}
}

// becauseChecker walks a file's declarations and records each because it
// cannot trace to a declaration: moves are the funcs with a because
// parameter (becauseParams), fields the fields that hold one
// (becauseFieldsOf); called marks the callee of each call seen, so a move
// seen elsewhere is one taken as a value.
type becauseChecker struct {
	vars, funcs map[string]bool
	moves       map[string]int
	fields      map[string]map[string]int
	fset        *token.FileSet
	fn          *ast.FuncDecl
	called      map[ast.Node]bool
	errs        []string
	calls       int
}

func (c *becauseChecker) fail(n ast.Node, format string, args ...any) {
	c.errs = append(c.errs, c.fset.Position(n.Pos()).String()+": "+strings.TrimSpace(fmt.Sprintf(format, args...)))
}

// file checks file f: each func's body, and its package-level
// declarations, where no because is declared.
func (c *becauseChecker) file(f *ast.File) {
	for _, d := range f.Decls {
		c.fn, c.called = nil, map[ast.Node]bool{}
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				c.fn = d
				ast.Inspect(d.Body, c.visit)
			}
		case *ast.GenDecl:
			for _, sp := range d.Specs {
				if vs, ok := sp.(*ast.ValueSpec); ok && isBecause(vs.Type) {
					c.fail(vs, "a because declared outside because.go")
				}
			}
			ast.Inspect(d, c.visit)
		}
	}
}

func isBecause(e ast.Expr) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == "because"
}

func (c *becauseChecker) visit(n ast.Node) bool {
	switch n := n.(type) {
	case *ast.CompositeLit:
		c.literal(n)
	case *ast.CallExpr:
		c.called[n.Fun] = true
		if sel, ok := n.Fun.(*ast.SelectorExpr); ok {
			c.called[sel.Sel] = true
		}
		c.call(n)
	case *ast.SelectorExpr:
		if _, ok := c.moves[n.Sel.Name]; ok && !c.called[n] {
			c.fail(n, "%s taken as a value: a move to you is called, never passed on", n.Sel.Name)
		}
		c.called[n.Sel] = true
	case *ast.Ident:
		if _, ok := c.moves[n.Name]; ok && !c.called[n] {
			c.fail(n, "%s taken as a value: a move to you is called, never passed on", n.Name)
		}
	case *ast.AssignStmt:
		for i, l := range n.Lhs {
			if sel, ok := l.(*ast.SelectorExpr); ok && c.isField(sel.Sel.Name) && i < len(n.Rhs) {
				c.check(n.Rhs[i], "an assignment to "+sel.Sel.Name)
			}
		}
	}
	return true
}

// isField reports whether name is a field that holds a because, of any of
// the package's structs.
func (c *becauseChecker) isField(name string) bool {
	for _, fs := range c.fields {
		if _, ok := fs[name]; ok {
			return true
		}
	}
	return false
}

// literal checks a because built outside because.go (never), the because
// of a needsYou or of an operator's end problem, and the because of any
// other struct's field that holds one.
func (c *becauseChecker) literal(n *ast.CompositeLit) {
	id, ok := n.Type.(*ast.Ident)
	if !ok {
		return
	}
	switch id.Name {
	case "because":
		c.fail(n, "a because built outside because.go")
	case "needsYou":
		switch {
		case len(n.Elts) == 0: // none
		case len(n.Elts) == 2 && !isKeyed(n.Elts[0]):
			c.calls++
			c.check(n.Elts[1], "a needsYou")
		default:
			if b := keyed(n, "b"); b != nil {
				c.calls++
				c.check(b, "a needsYou")
			} else {
				c.fail(n, "a needsYou without its because")
			}
		}
	case "endProblem":
		if op := keyed(n, "operator"); op != nil {
			if b := keyed(n, "b"); b != nil {
				c.check(b, "an operator problem")
			} else {
				c.fail(n, "an operator problem without its because")
			}
		}
	default:
		for name, i := range c.fields[id.Name] {
			if v := keyed(n, name); v != nil {
				c.check(v, "the "+name+" of a "+id.Name)
			} else if len(n.Elts) > i && !isKeyed(n.Elts[i]) {
				c.check(n.Elts[i], "the "+name+" of a "+id.Name)
			}
		}
	}
}

// call checks the because of a move to you, the argument at its because
// parameter, and a wait on you set outside toYou.
func (c *becauseChecker) call(n *ast.CallExpr) {
	var name string
	switch f := n.Fun.(type) {
	case *ast.Ident:
		name = f.Name
	case *ast.SelectorExpr:
		name = f.Sel.Name
		if name == "Set" && len(n.Args) == 2 {
			if lit, ok := n.Args[0].(*ast.BasicLit); ok && lit.Value == `"waits_who"` {
				if id, ok := n.Args[1].(*ast.Ident); ok && id.Name == "waitsYou" {
					c.fail(n, "a wait on you set outside toYou")
				}
			}
		}
	}
	if name == "TransitionTask" {
		c.transition(n)
	}
	i, ok := c.moves[name]
	if !ok || i >= len(n.Args) {
		return
	}
	c.calls++
	c.check(n.Args[i], "the because of "+name)
}

// transition checks a transition to you: its update gives its reason
// through toYou (whose because the call check holds), or a declared
// because's words, never words of its own. A transition that keeps the
// task on you with words of its own (a stay that marks Codex, a questions
// wait) sets no class: onYouClass reads past words no because declares.
func (c *becauseChecker) transition(n *ast.CallExpr) {
	if len(n.Args) < 5 {
		return
	}
	if sel, ok := n.Args[3].(*ast.SelectorExpr); !ok || sel.Sel.Name != "TaskNeedsYou" {
		return
	}
	fl, ok := n.Args[len(n.Args)-1].(*ast.FuncLit)
	if !ok {
		return
	}
	c.calls++
	ast.Inspect(fl.Body, func(m ast.Node) bool {
		call, ok := m.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Because" && len(call.Args) == 1 {
			w, ok := call.Args[0].(*ast.SelectorExpr)
			if !ok || w.Sel.Name != "words" || !c.traces(w.X, map[string]bool{}) {
				c.fail(call, "a move to you gives a reason no declared because says")
			}
		}
		return true
	})
}

// check fails e unless it traces to a declared because: a declared var, a
// call of a func of because.go, a field that holds one, or a parameter or
// local of c.fn whose every assignment traces so.
func (c *becauseChecker) check(e ast.Expr, what string) {
	if !c.traces(e, map[string]bool{}) {
		c.fail(e, "%s is not a declared because", what)
	}
}

func (c *becauseChecker) traces(e ast.Expr, seen map[string]bool) bool {
	switch e := e.(type) {
	case *ast.Ident:
		if c.vars[e.Name] {
			return true
		}
		return c.local(e.Name, seen)
	case *ast.CallExpr:
		id, ok := e.Fun.(*ast.Ident)
		return ok && c.funcs[id.Name]
	case *ast.SelectorExpr:
		return c.isField(e.Sel.Name)
	case *ast.ParenExpr:
		return c.traces(e.X, seen)
	}
	return false
}

// local reports whether name is a parameter of c.fn of type because, or a
// local of c.fn whose every assignment traces to a declared because (none
// at the package level).
func (c *becauseChecker) local(name string, seen map[string]bool) bool {
	if c.fn == nil {
		return false
	}
	if seen[name] {
		return true
	}
	seen[name] = true
	for _, p := range c.fn.Type.Params.List {
		for _, n := range p.Names {
			if id, ok := p.Type.(*ast.Ident); ok && n.Name == name && id.Name == "because" {
				return true
			}
		}
	}
	found, ok := false, true
	ast.Inspect(c.fn.Body, func(n ast.Node) bool {
		switch n := n.(type) {
		case *ast.AssignStmt:
			for i, l := range n.Lhs {
				if id, isID := l.(*ast.Ident); isID && id.Name == name && i < len(n.Rhs) {
					found = true
					ok = ok && c.traces(n.Rhs[i], seen)
				}
			}
		case *ast.ValueSpec:
			for i, id := range n.Names {
				if id.Name == name {
					found = true
					ok = ok && i < len(n.Values) && c.traces(n.Values[i], seen)
				}
			}
		}
		return true
	})
	return found && ok
}

func isKeyed(e ast.Expr) bool {
	_, ok := e.(*ast.KeyValueExpr)
	return ok
}

// keyed is the value of key in composite literal n, nil when it has none.
func keyed(n *ast.CompositeLit, key string) ast.Expr {
	for _, el := range n.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			if id, ok := kv.Key.(*ast.Ident); ok && id.Name == key {
				return kv.Value
			}
		}
	}
	return nil
}
