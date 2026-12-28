package buttonserve

import (
	"go/ast"
	"go/parser"
	gotoken "go/token"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// In a text that a person reads the product is Magnum. In lower case it is a command or a program, which its text names
// whole: `magnum …` in backticks, magnum-slack, magnum buttons serve.
func TestTheTextsOfSlackNameTheProductMagnum(t *testing.T) {
	t.Parallel()
	program := regexp.MustCompile("`magnum [^`]*`|\\bmagnum-slack\\b|\\bmagnum buttons serve\\b|/magnum/")
	product := regexp.MustCompile(`\bmagnum\b`)
	files := []string{"../engine/clicks.go", "../engine/review_click.go", "../engine/account_switch.go", "../factory/go_on_slack.go", "../factory/answers_slack.go"}
	for _, dir := range []string{".", "../slackbridge", "../waitact"} {
		found, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil || len(found) == 0 {
			t.Fatalf("the files of %s: %v (%v)", dir, found, err)
		}
		files = append(files, found...)
	}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		set := gotoken.NewFileSet()
		file, err := parser.ParseFile(set, f, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(file, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == gotoken.STRING && product.MatchString(program.ReplaceAllString(l.Value, "")) {
				t.Errorf("%s: %s: write Magnum, or name the command or the program whole", set.Position(l.Pos()), l.Value)
			}
			return true
		})
	}
}
