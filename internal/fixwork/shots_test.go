package fixwork

import (
	"maps"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// The uploads of a PR description in these tests, in GitHub's own shape: an
// attachment URL ends in a uuid-like id.
const (
	shotA   = "https://github.com/user-attachments/assets/0f1e2d3c-1111-4222-8333-444455556666"
	shotB   = "https://github.com/user-attachments/assets/aaaabbbb-1111-4222-8333-444455556666"
	shotC   = "https://github.com/user-attachments/assets/cccc0000-1111-4222-8333-444455556666"
	shotD   = "https://github.com/user-attachments/assets/dddd0000-1111-4222-8333-444455556666"
	shotE   = "https://github.com/user-attachments/assets/eeee0000-1111-4222-8333-444455556666"
	shotF   = "https://github.com/user-attachments/assets/ffff0000-1111-4222-8333-444455556666"
	shotG   = "https://github.com/user-attachments/assets/99990000-1111-4222-8333-444455556666"
	newShot = "https://github.com/user-attachments/assets/12345678-1111-4222-8333-444455556666"
)

// description is a PR description shaped like a real one, its images the
// URLs given: a (an <img> tag, attributes in the order GitHub writes them),
// b (a markdown image), c (a markdown image with a title), f (an <img> tag
// of another case, its src in single quotes, after another attribute);
// code is the URL of the images that a fence, a tilde fence and an inline
// code span hold, which are no image of the description. The prose names a
// as text too, which is no image either.
func description(a, b, c, f, code string) string {
	return "## Summary\n\nAdds the passkey button to the login page. The old shot " + a + " is in the table below.\n\n" +
		"<img width=\"480\" alt=\"Login page\" src=\"" + a + "\">\n\n" +
		"| Page | Shot |\n|---|---|\n| Offers | ![Offers list](" + b + ") |\n\n" +
		"![Empty list](" + c + " \"The empty list\")\n\n" +
		"```md\n![in a fence](" + code + ")\n<img src=\"" + code + "\">\n```\n\n" +
		"~~~html\n<img alt=\"in a tilde fence\" src=\"" + code + "\">\n~~~\n\n" +
		"Write `![an inline image](" + code + ")` for a shot, as in <IMG alt='Profile' SRC='" + f + "' height=40>.\n\n" +
		"## Checklist\n\n- [x] Tested\n"
}

func TestDescriptionImagesReadImgTagsAndMarkdownOutsideCode(t *testing.T) {
	got := DescriptionImages(description(shotA, shotB, shotC, shotF, shotD))
	if want := []string{shotA, shotB, shotC, shotF}; !slices.Equal(got, want) {
		t.Errorf("DescriptionImages = %q\nwant %q", got, want)
	}
}

func TestDescriptionImagesNamesEachImageOnceInTheOrderItComes(t *testing.T) {
	body := "![one](" + shotA + ")\n\n<img src=\"" + shotB + "\" alt=\"two\">\n\n<img alt=\"again\" src=\"" + shotA + "\">\n![three](" + shotC + ")\n![two again](" + shotB + ")\n"
	if got, want := DescriptionImages(body), []string{shotA, shotB, shotC}; !slices.Equal(got, want) {
		t.Errorf("DescriptionImages = %q, want %q", got, want)
	}
	if got := DescriptionImages(""); len(got) != 0 {
		t.Errorf("DescriptionImages of nothing = %q", got)
	}
}

func TestDescriptionImagesReadsTheSrcAndOnlyTheSrcOfATag(t *testing.T) {
	cases := map[string]struct {
		body string
		want []string
	}{
		"src first, alt after":            {`<img src="` + shotA + `" alt="Login">`, []string{shotA}},
		"width, alt, then src":            {`<img width="480" alt="Login page" src="` + shotA + `">`, []string{shotA}},
		"single quotes":                   {`<img src='` + shotA + `'>`, []string{shotA}},
		"upper case":                      {`<IMG SRC="` + shotA + `" />`, []string{shotA}},
		"a greater-than sign in the alt":  {`<img alt="a > b" src="` + shotA + `">`, []string{shotA}},
		"a line break inside the tag":     {"<img\n  width=\"480\"\n  src=\"" + shotA + "\"\n>", []string{shotA}},
		"data-src is no src":              {`<img data-src="` + shotB + `" alt="lazy">`, nil},
		"an anchor's href is no image":    {`<a href="` + shotB + `">the shot</a>`, nil},
		"a link is no image":              {`[the shot](` + shotB + `)`, nil},
		"a markdown image with a title":   {`![Login](` + shotA + ` 'Login page')`, []string{shotA}},
		"a markdown image, spaces inside": {`![Login]( ` + shotA + ` )`, []string{shotA}},
		"an image link":                   {`[![Login](` + shotA + `)](https://example.com/login)`, []string{shotA}},
		"a src without a quote":           {`<img src=` + shotA + `>`, nil},
		"two on a line":                   {`<img src="` + shotA + `"><img src="` + shotB + `">`, []string{shotA, shotB}},
		"an empty src":                    {`<img src="" alt="none">`, nil},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := DescriptionImages(c.body); !slices.Equal(got, c.want) {
				t.Errorf("DescriptionImages(%q) = %q, want %q", c.body, got, c.want)
			}
		})
	}
}

// What is code, or hidden, is no image of the description: a fence that
// never closes runs to the end of the body, a longer fence is not closed by
// a shorter one, and an HTML comment (the hidden lines magnum and other
// tools keep in a body) shows nothing.
func TestDescriptionImagesLeavesOutWhatCodeAndCommentsHold(t *testing.T) {
	cases := map[string]struct {
		body string
		want []string
	}{
		"an unclosed fence": {"![a](" + shotA + ")\n```\n![b](" + shotB + ")\n", []string{shotA}},
		"a longer fence, a shorter line inside": {
			"````md\n```\n![b](" + shotB + ")\n```\n````\n![a](" + shotA + ")\n", []string{shotA}},
		"an indented fence":       {"- item\n\n  ```\n  ![b](" + shotB + ")\n  ```\n\n![a](" + shotA + ")\n", []string{shotA}},
		"a fence with a language": {"```ruby\n# ![b](" + shotB + ")\n```\n![a](" + shotA + ")\n", []string{shotA}},
		"a double-backtick span":  {"Use ``![b](" + shotB + ")`` or ![a](" + shotA + ")", []string{shotA}},
		"a span that never closes is text": {
			"A stray ` before ![a](" + shotA + ")\nand after", []string{shotA}},
		"a comment on a line":    {"<!-- ![b](" + shotB + ") -->\n![a](" + shotA + ")\n", []string{shotA}},
		"a comment over lines":   {"<!-- magnum factory: the Known list\n<img src=\"" + shotB + "\">\n-->\n![a](" + shotA + ")\n", []string{shotA}},
		"an image after a fence": {"```\ncode\n```\n![a](" + shotA + ")\n", []string{shotA}},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if got := DescriptionImages(c.body); !slices.Equal(got, c.want) {
				t.Errorf("DescriptionImages(%q) = %q, want %q", c.body, got, c.want)
			}
		})
	}
}

func TestSwapImagesChangesOnlyTheImagesURLs(t *testing.T) {
	before := description(shotA, shotB, shotC, shotF, shotD)
	got, n := SwapImages(before, map[string]string{shotA: newShot, shotC: shotG, shotD: shotE, shotF: shotF, "https://example.com/never.png": newShot})
	// shotA is swapped in its tag, not in the prose that names it; shotC is
	// a titled markdown image; shotD is only in code, which stays; shotF
	// maps to itself, which is no change.
	want := strings.Replace(description(newShot, shotB, shotG, shotF, shotD), "The old shot "+newShot, "The old shot "+shotA, 1)
	if got != want {
		t.Errorf("SwapImages =\n%s\nwant\n%s", got, want)
	}
	if n != 2 {
		t.Errorf("SwapImages counted %d replacements, want 2 (the tag and the titled image)", n)
	}
	if !strings.Contains(got, "The old shot "+shotA+" is in the table") {
		t.Error("the prose that names the old URL was changed")
	}
}

func TestSwapImagesReplacesAURLThatAnImageRepeats(t *testing.T) {
	body := "![one](" + shotA + ")\n\n<img alt=\"two\" src=\"" + shotA + "\">\n\n![three](" + shotB + ")\n"
	got, n := SwapImages(body, map[string]string{shotA: newShot})
	want := "![one](" + newShot + ")\n\n<img alt=\"two\" src=\"" + newShot + "\">\n\n![three](" + shotB + ")\n"
	if got != want || n != 2 {
		t.Errorf("SwapImages = %q, %d; want %q, 2", got, n, want)
	}
}

func TestSwapImagesKeepsABodyWithNothingToSwapByteForByte(t *testing.T) {
	body := description(shotA, shotB, shotC, shotF, shotD) + "\r\n\ttrailing \x00 bytes  \n"
	for name, swap := range map[string]map[string]string{"nil": nil, "no match": {shotG: newShot}, "only code": {shotD: newShot}} {
		if got, n := SwapImages(body, swap); got != body || n != 0 {
			t.Errorf("%s: SwapImages changed the body or counted %d", name, n)
		}
	}
}

// A replacement that would end the URL's quotes or parentheses early is no
// URL of an image: the body keeps the old one.
func TestSwapImagesNeverWritesAReplacementThatBreaksTheMarkup(t *testing.T) {
	body := "![one](" + shotA + ")\n<img src=\"" + shotB + "\">\n"
	for _, bad := range []string{"", "x\" onerror=\"y", "a b", "a)b", "a'b", "a<b", "a>b", "a`b", "a\nb"} {
		if got, n := SwapImages(body, map[string]string{shotA: bad, shotB: bad}); got != body || n != 0 {
			t.Errorf("SwapImages with %q = %q, %d; want the body as it was", bad, got, n)
		}
	}
}

func TestAttachmentURLIsAGitHubUploadWithAnID(t *testing.T) {
	for url, want := range map[string]bool{
		shotA: true,
		"https://github.com/user-attachments/assets/0f1e2d3c": true,
		"https://github.com/user-attachments/assets/":         false,
		"https://github.com/user-attachments/assets":          false,
		"http://github.com/user-attachments/assets/0f1e2d3c":  false,
		"https://github.com/user-attachments/files/123/a.png": false,
		"https://example.com/user-attachments/assets/0f1e":    false,
		"https://github.com/user-attachments/assets/0f 1e":    false,
		"https://github.com/user-attachments/assets/0f\"1e":   false,
		"https://github.com/user-attachments/assets/0f'1e":    false,
		"https://github.com/user-attachments/assets/0f\n1e":   false,
		"https://github.com/user-attachments/assets/0f)1e":    false,
		" https://github.com/user-attachments/assets/0f1e":    false,
		"": false,
	} {
		if got := AttachmentURL(url); got != want {
			t.Errorf("AttachmentURL(%q) = %v, want %v", url, got, want)
		}
	}
}

// gh's --attach appends one line per token to the description,
// `![<token>](<attachment URL>)`: the factory reads the upload each token
// got, then drops the lines and swaps the old shots for the new URLs.
func appended(lines ...string) string { return "\n" + strings.Join(lines, "\n") + "\n" }

func TestReadAttachedMapsEachTokenToItsUpload(t *testing.T) {
	body := description(shotA, shotB, shotC, shotF, shotD) + appended(
		"![magnum-retake-01]("+newShot+")",
		"![magnum-retake-02]("+shotG+")",
		"![magnum-retake-04]("+shotE+")",
	)
	got := ReadAttached(body, []string{"magnum-retake-01", "magnum-retake-02", "magnum-retake-03"})
	want := map[string]string{"magnum-retake-01": newShot, "magnum-retake-02": shotG}
	if !maps.Equal(got, want) {
		t.Errorf("ReadAttached = %v, want %v (no line for 03, 04 is no token asked for)", got, want)
	}
}

func TestAttachedTokensAreThoseOfAPrefixOnTheirOwnLinesEachOnce(t *testing.T) {
	body := description(shotA, shotB, shotC, shotF, shotD) + appended(
		"![magnum-retake-a1b2c3-01]("+newShot+")",
		"![Settings page]("+shotG+")",
		"![magnum-retake-01]("+shotE+")",
		"see ![magnum-retake-02]("+shotE+") inline",
		"![magnum-retake-a1b2c3-01]("+shotG+")",
		"![magnum-retake-03](https://example.com/x.png)",
	)
	got := AttachedTokens(body, "magnum-retake-")
	if want := []string{"magnum-retake-a1b2c3-01", "magnum-retake-01"}; !slices.Equal(got, want) {
		t.Errorf("AttachedTokens = %q, want %q (an inline image, another alt or a link off GitHub's uploads is none)", got, want)
	}
}

func TestReadAttachedTakesTheLastLineOfATokenAndOnlyALineAloneThatIsAnUpload(t *testing.T) {
	body := "intro\n" +
		"![t1](" + shotA + ")\n" + // an older line of the same token
		"![t1](" + shotB + ")\r\n" + // the last one wins, whatever its line ends with
		"  ![t2](" + shotC + ")  \n" + // spaces around the line are no text
		"text ![t3](" + shotD + ")\n" + // not alone on its line
		"![t3](" + shotD + ") text\n" +
		"![t4](https://example.com/shot.png)\n" + // not an upload
		"![t5]()\n" +
		"[t6](" + shotE + ")\n" + // a link, not an image
		"<img alt=\"t7\" src=\"" + shotF + "\">\n"
	got := ReadAttached(body, []string{"t1", "t2", "t3", "t4", "t5", "t6", "t7"})
	want := map[string]string{"t1": shotB, "t2": shotC}
	if !maps.Equal(got, want) {
		t.Errorf("ReadAttached = %v, want %v", got, want)
	}
	if got := ReadAttached(body, nil); got == nil || len(got) != 0 {
		t.Errorf("ReadAttached for no token = %v, want an empty map", got)
	}
}

func TestDropAttachedLeavesTheRestByteForByte(t *testing.T) {
	original := description(shotA, shotB, shotC, shotF, shotD) + "\r\n\ttrailing  \n"
	tokens := []string{"magnum-retake-01", "magnum-retake-02"}
	cases := map[string]string{
		"one line after a blank line": "\n![magnum-retake-01](" + newShot + ")\n",
		"two lines":                   "\n![magnum-retake-01](" + newShot + ")\n![magnum-retake-02](" + shotG + ")\n",
		"two blank lines, a gap":      "\n\n![magnum-retake-01](" + newShot + ")\n\n![magnum-retake-02](" + shotG + ")\n",
		"no blank line before":        "![magnum-retake-01](" + newShot + ")\n",
		"a carriage return":           "\r\n![magnum-retake-01](" + newShot + ")\r\n",
	}
	for name, add := range cases {
		t.Run(name, func(t *testing.T) {
			if got := DropAttached(original+add, tokens); got != original {
				t.Errorf("DropAttached =\n%q\nwant\n%q", got, original)
			}
		})
	}
	t.Run("the last line has no line break", func(t *testing.T) {
		before := "Adds the button."
		if got := DropAttached(before+"\n\n![magnum-retake-01]("+newShot+")", tokens); got != before {
			t.Errorf("DropAttached = %q, want %q", got, before)
		}
		withBreak := "Adds the button.\n"
		if got := DropAttached(withBreak+"\n![magnum-retake-01]("+newShot+")\n", tokens); got != withBreak {
			t.Errorf("DropAttached = %q, want %q", got, withBreak)
		}
	})
}

func TestDropAttachedKeepsEveryLineThatIsNotAnAttachOfItsTokens(t *testing.T) {
	body := "Top\n\n" +
		"![magnum-retake-01](" + shotA + ")\n" +
		"\nMiddle\n\n" +
		"![other](" + shotB + ")\n" + // another token
		"![magnum-retake-01](https://example.com/shot.png)\n" + // not an attachment
		"text ![magnum-retake-01](" + shotC + ")\n" + // not alone on its line
		"\nBottom\n"
	// The first of them is a line of the token wherever it stands: it goes
	// with the blank line above it, as gh's own line does. The others are
	// not lines of an upload of the token.
	want := "Top\n" +
		"\nMiddle\n\n" +
		"![other](" + shotB + ")\n" +
		"![magnum-retake-01](https://example.com/shot.png)\n" +
		"text ![magnum-retake-01](" + shotC + ")\n" +
		"\nBottom\n"
	if got := DropAttached(body, []string{"magnum-retake-01"}); got != want {
		t.Errorf("DropAttached =\n%q\nwant\n%q", got, want)
	}
	if got := DropAttached(body, nil); got != body {
		t.Error("DropAttached for no token changed the body")
	}
	if got := DropAttached("", []string{"t"}); got != "" {
		t.Errorf("DropAttached of nothing = %q", got)
	}
}

func TestAStaleScreenshotEntryReadsItsImagePagesStateAndReason(t *testing.T) {
	cases := map[string]StaleShot{
		shotA + " /login with the passkey button shown: the button's label changed": {
			URL: shotA, Page: "/login", State: "with the passkey button shown", Why: "the button's label changed"},
		shotA + " /offers?tab=draft an empty list: the title changed: it says Drafts now": {
			URL: shotA, Page: "/offers?tab=draft", State: "an empty list", Why: "the title changed: it says Drafts now"},
		"  " + shotB + "\t/account/settings   the  profile   tab:  the layout moved  ": {
			URL: shotB, Page: "/account/settings", State: "the profile tab", Why: "the layout moved"},
		shotC + " / home, signed out: the hero text changed": {
			URL: shotC, Page: "/", State: "home, signed out", Why: "the hero text changed"},
	}
	for entry, want := range cases {
		got, ok := ReadStaleShot(entry)
		if !ok || got != want {
			t.Errorf("ReadStaleShot(%q) = %+v, %v\nwant %+v", entry, got, ok, want)
		}
	}
}

func TestAStaleScreenshotEntryThatDoesNotReadIsNotTaken(t *testing.T) {
	for name, entry := range map[string]string{
		"nothing":                   "",
		"the image alone":           shotA,
		"no page":                   shotA + " the login page: the label changed",
		"a page without its slash":  shotA + " login the form: the label changed",
		"no state":                  shotA + " /login: the label changed",
		"an empty state":            shotA + " /login : the label changed",
		"no reason":                 shotA + " /login the form:",
		"an empty reason":           shotA + " /login the form:  ",
		"no colon":                  shotA + " /login the form the label changed",
		"a colon without a space":   shotA + " /login the form:the label changed",
		"an http image":             "http://github.com/user-attachments/assets/0f1e2d3c /login the form: the label changed",
		"a path for an image":       "/images/login.png /login the form: the label changed",
		"no host":                   "https:///assets/0f1e /login the form: the label changed",
		"a quote in the image":      "https://github.com/user-attachments/assets/0f\"1e /login the form: the label changed",
		"a bullet left on":          "- " + shotA + " /login the form: the label changed",
		"the page before the image": "/login " + shotA + " the form: the label changed",
		"a page past its length":    shotA + " /" + strings.Repeat("p", 200) + " the form: the label changed",
	} {
		if got, ok := ReadStaleShot(entry); ok {
			t.Errorf("%s: ReadStaleShot(%q) = %+v, want none", name, entry, got)
		}
	}
}

func TestAStaleScreenshotEntryKeepsItsStateAndReasonToASaneLength(t *testing.T) {
	state, why := strings.Repeat("s", 400), strings.Repeat("é", 900)
	got, ok := ReadStaleShot(shotA + " /login " + state + ": " + why)
	if !ok {
		t.Fatal("ReadStaleShot did not read a long entry")
	}
	if n := utf8.RuneCountInString(got.State); n == 0 || n > maxStaleStateRunes || !strings.HasSuffix(got.State, "…") {
		t.Errorf("State has %d runes, want at most %d with an ellipsis", n, maxStaleStateRunes)
	}
	if n := utf8.RuneCountInString(got.Why); n == 0 || n > maxStaleWhyRunes || !strings.HasSuffix(got.Why, "…") {
		t.Errorf("Why has %d runes, want at most %d with an ellipsis", n, maxStaleWhyRunes)
	}
	if got.URL != shotA || got.Page != "/login" {
		t.Errorf("the image and the page changed: %+v", got)
	}
}
