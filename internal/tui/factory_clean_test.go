package tui

import (
	"reflect"
	"testing"
)

// Every string a task's card or a factory row carries, nested ones included,
// comes out of its cleaner free of escapes and control characters, and the
// cleaner leaves the data it was given as it was (the row and its card share
// their PR, their Jira words and their staging cells, which a painter never
// changes). The cleaners are lists kept by hand: every string a card or a
// row can carry is given the payload, and checked in what the cleaner
// returns: the exported fields, the unexported ones of this package's own
// types (the card's and the row's, and those nested in them), an `any`
// (given the payload as a string) and the strings in slices, maps, arrays and
// pointers. So a field added to the card, the row or a type nested in them is
// covered without one more line here, and fails until its cleaner names it.
// A field that no frame draws and whose cleaning would change what magnum
// goes by belongs in unsanitizedEnums, with the reason; none does so far (the
// keys read the model's own data, never the painter's copy). An unexported
// field the screen sets when it builds the card, and cleans where it draws
// it or builds from its own words, belongs in unsanitizedUnexported, by its
// path and with the reason. What it cannot see: the unexported fields of
// another package's types (the screen cannot read them either), an interface
// with methods (fillStrings panics at one) and anything deeper than 8 levels.
func TestEveryStringOfTheTaskCardAndTheFactoryRowIsCleaned(t *testing.T) {
	var card, cardKept TaskCard
	fillStrings(reflect.ValueOf(&card).Elem(), 0)
	fillStrings(reflect.ValueOf(&cardKept).Elem(), 0)
	var row, rowKept FactoryRow
	fillStrings(reflect.ValueOf(&row).Elem(), 0)
	fillStrings(reflect.ValueOf(&rowKept).Elem(), 0)
	if card.PRInfo == nil || card.Stagings == nil || card.JiraPlan == nil || row.PR == nil || row.PR.Facts == nil || row.Findings == nil {
		t.Fatal("the payload did not reach the nested fields")
	}
	if len(card.Hints) == 0 || card.Hints[0].key != escPayload || card.mark == nil || card.mark.long != escPayload {
		t.Fatal("the payload did not reach the unexported fields")
	}
	for _, c := range []struct {
		name        string
		cleaned     any
		given, kept any
	}{
		{"TaskCard", cleanTaskCard(card), card, cardKept},
		{"FactoryRow", cleanFactoryRow(row), row, rowKept},
	} {
		var bad []string
		unsafeStrings(reflect.ValueOf(c.cleaned), c.name, &bad)
		for _, p := range bad {
			t.Errorf("%s keeps an escape or a control character", p)
		}
		if !reflect.DeepEqual(c.given, c.kept) {
			t.Errorf("cleaning a %s changed the data it was given", c.name)
		}
	}
}
