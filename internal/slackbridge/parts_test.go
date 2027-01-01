package slackbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/buttonwire"
	"github.com/zhuravel/magnum/internal/slackbridge/slacktest"
)

func TestHostileTextStaysText(t *testing.T) {
	t.Parallel()
	bad := "<!channel> <@U0ALICE> <https://evil.example|ok> & \x07\x1b[31m\u202eabc\r"
	w := aWait()
	w.Title, w.Kind, w.Question, w.Context = bad, bad, bad, bad
	w.Options = []buttonwire.Option{{Label: bad, Means: bad}}
	w.Offers[0].Label = bad
	rec := &record{Wait: w, Phase: phaseOpen, Note: bad}
	text, blocks := render(rec, "n1")
	parsed := []string{text} // where Slack looks for mentions, links and commands
	written := 0
	for _, x := range texts(blocks) {
		if x["type"] != "plain_text" {
			parsed = append(parsed, str(x, "text"))
		} else if strings.Contains(str(x, "text"), "<!channel> <@U0ALICE> <https://evil.example|ok> &") {
			written++
		}
	}
	for _, x := range []string{"<!channel", "<@U0ALICE", "<https://evil"} {
		if s := strings.Join(parsed, "\n"); strings.Contains(s, x) {
			t.Errorf("Slack parses %q in %s", x, s)
		}
	}
	if !strings.Contains(text, "&lt;!channel&gt;") || written != 5 { // title and kind, question, option, context, note
		t.Errorf("the text is gone in %d places: %s", written, jsonOf(blocks))
	}
	for _, x := range []string{"&amp;lt;", `\u0007`, `\u001b`, "\u202e", `\r`} {
		if strings.Contains(jsonOf(blocks)+text, x) {
			t.Errorf("the message holds %q", x)
		}
	}
}

// texts gives the text objects of blocks, those of buttons left out.
func texts(blocks []block) []object {
	var out []object
	for _, b := range blocks {
		if x, ok := b["text"].(object); ok {
			out = append(out, x)
		}
		if b["type"] == "context" {
			out = append(out, b["elements"].([]object)...)
		}
	}
	return out
}

func TestTheLargestWaitFitsSlacksLimits(t *testing.T) {
	t.Parallel()
	w := buttonwire.Wait{Key: "k", Title: strings.Repeat("&", buttonwire.MaxTitle), Kind: strings.Repeat("&", buttonwire.MaxKind),
		Question: strings.Repeat("é&", buttonwire.MaxQuestion/2), Context: strings.Repeat("&", buttonwire.MaxContext),
		Link: "https://example.com/" + strings.Repeat("a", buttonwire.MaxLink-20)}
	for i := range buttonwire.MaxOptions {
		l := strings.Repeat("&", buttonwire.MaxLabel-3) + fmt.Sprint(i)
		w.Options = append(w.Options, buttonwire.Option{Label: l, Means: strings.Repeat("&", buttonwire.MaxMeans)})
		w.Offers = append(w.Offers, buttonwire.Offer{ID: offerID(fmt.Sprint("o", i)), Label: l, Group: buttonwire.GroupOption})
	}
	for i := range buttonwire.MaxOffers - buttonwire.MaxOptions {
		w.Offers = append(w.Offers, buttonwire.Offer{ID: offerID(fmt.Sprint("r", i)), Label: strings.Repeat("&", buttonwire.MaxLabel), Group: buttonwire.GroupRemind})
	}
	text, blocks := render(&record{Wait: w, Phase: phaseOpen, Note: strings.Repeat("&", buttonwire.MaxWords)}, "n1")
	if i := strings.LastIndex(text, "&"); !strings.Contains(text[i:], ";") {
		t.Errorf("the text ends in half an entity: %s", text[i:])
	}
	if n := utf8.RuneCountInString(text); n == 0 || n > 4000 {
		t.Errorf("the text has %d characters", n)
	}
	if len(blocks) > 50 {
		t.Errorf("%d blocks", len(blocks))
	}
	ids := map[string]bool{}
	for _, b := range blocks {
		checkBlock(t, b, ids)
	}
}

// checkBlock holds a block to the limits of docs.slack.dev/reference/block-kit.
func checkBlock(t *testing.T, b object, ids map[string]bool) {
	t.Helper()
	long := func(what string, v any, most int) {
		t.Helper()
		s, _ := v.(string)
		if n := utf8.RuneCountInString(s); n == 0 || n > most {
			t.Errorf("%s of a %s has %d characters", what, b["type"], n)
		}
	}
	switch b["type"] {
	case "section":
		long("text", str(b, "text", "text"), 3000)
	case "context":
		for _, e := range b["elements"].([]object) {
			long("text", e["text"], 3000)
		}
	case "actions":
		id, _ := b["block_id"].(string)
		if els := b["elements"].([]object); len(els) == 0 || len(els) > 25 || len(id) > 255 || ids[id] {
			t.Errorf("an actions block %q of %d", id, len(els))
		}
		ids[id] = true
		seen := map[any]bool{}
		for _, e := range b["elements"].([]object) {
			if seen[e["action_id"]] {
				t.Errorf("action %v twice in a block", e["action_id"])
			}
			seen[e["action_id"]] = true
			if e["type"] == "button" {
				long("label", str(e, "text", "text"), 75)
				continue
			}
			opts := e["options"].([]object)
			if len(opts) == 0 || len(opts) > 100 {
				t.Errorf("%d options", len(opts))
			}
			for _, o := range opts {
				long("option", str(o, "text", "text"), 75)
				long("value", o["value"], 150)
			}
		}
	default:
		t.Errorf("a block %v", b["type"])
	}
}

func TestLoadConfig(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	good := `{"socket":"/run/magnum-buttons/s","serve_uid":990,"serve_cgroup":"/user.slice/user-1234.slice/magnum-buttons.service","team":"T0EXAMPLE","user":"U0EXAMPLE",
		"channel":"C0EXAMPLE","state_dir":"/var/lib/magnum-slack","health_file":"/var/lib/magnum-slack-health/health.json"}`
	write := func(s string, mode os.FileMode) string {
		p := filepath.Join(dir, "c.json")
		_ = os.Remove(p)
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, mode); err != nil {
			t.Fatal(err)
		}
		return p
	}
	uid := os.Getuid()
	c, err := LoadConfig(write(good, 0o644), uid)
	if err != nil || c.ServeUID != 990 || c.HealthFile != "/var/lib/magnum-slack-health/health.json" {
		t.Fatalf("%+v, %v", c, err)
	}
	if _, err := LoadConfig(filepath.Join(dir, "none"), uid); !errors.Is(err, ErrOff) {
		t.Errorf("no file: %v, want ErrOff", err)
	}
	if _, err := LoadConfig(write(good, 0o664), uid); !errors.Is(err, ErrConfig) {
		t.Errorf("a file its group can write: %v", err)
	}
	if _, err := LoadConfig(write(good, 0o644), uid+1); !errors.Is(err, ErrConfig) {
		t.Errorf("another owner's file: %v", err)
	}
	for from, to := range map[string]string{
		`"socket":"/run`: `"socket":"run`, `990`: `0`, `/magnum-buttons.service"`: `/user@1234.service/x.service"`, `T0EXAMPLE`: `team`, `U0EXAMPLE`: ``,
		`"C0EXAMPLE"`: `"#general"`, `/var/lib/magnum-slack"`: `state"`, `health.json"`: `"`, `/magnum-slack-health/health.json`: `/magnum-slack/messages.json`, `"team"`: `"teem"`, `}`: `} {}`,
	} {
		if _, err := LoadConfig(write(strings.Replace(good, from, to, 1), 0o644), uid); !errors.Is(err, ErrConfig) {
			t.Errorf("%s -> %s: %v", from, to, err)
		}
	}
}

func TestAConfigErrorQuotesNothingOfTheFile(t *testing.T) {
	t.Parallel()
	secret := slacktest.Token("xoxb")
	file := filepath.Join(t.TempDir(), "c.json")
	for _, s := range []string{`{"` + secret + `":1}`, `{"serve_uid":"` + secret + `"}`, `{"team":` + secret + `}`, `{"team":"` + secret + `"}`} {
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadConfig(file, os.Getuid()); !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), file) || strings.Contains(err.Error(), secret) {
			t.Errorf("%v", err)
		}
	}
}

func TestTheConfigIsReadFromTheFileWhoseOwnerWasChecked(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(file, []byte("checked"), 0o600); err != nil {
		t.Fatal(err)
	}
	b, err := readOwned(file, os.Getuid(), func() { // the runtime account puts another file in its place
		if err := errors.Join(os.Remove(file), os.WriteFile(file, []byte("other"), 0o600), os.Chmod(file, 0o666)); err != nil {
			t.Error(err)
		}
	})
	if err != nil || string(b) != "checked" {
		t.Errorf("%q, %v", b, err)
	}
	link := file + ".link"
	if err := errors.Join(os.Chmod(file, 0o600), os.Symlink(file, link)); err != nil {
		t.Fatal(err)
	}
	if _, err := readOwned(link, os.Getuid(), func() {}); err == nil {
		t.Error("a symlink was followed")
	}
}

func TestARotatedTokenIsRefusedWithTheReason(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for name, kind := range map[string]string{BotCredential: "xoxe.xoxb", AppCredential: "xoxe.xapp"} {
		s := slacktest.Token(kind)
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := ReadToken(dir, name)
		if !errors.Is(err, ErrConfig) || !strings.Contains(err.Error(), "rotation") || !strings.Contains(err.Error(), "12 hours") || strings.Contains(err.Error(), s) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestReadTokenNamesNoValue(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	app, bot := Token{slacktest.Token("xapp")}, Token{slacktest.Token("xoxb")}
	write := func(name, s string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ReadToken(dir, BotCredential); !errors.Is(err, ErrOff) {
		t.Errorf("no credential: %v", err)
	}
	if _, err := ReadToken("", BotCredential); !errors.Is(err, ErrOff) {
		t.Errorf("no folder: %v", err)
	}
	write(BotCredential, bot.s+"\n")
	write(AppCredential, app.s)
	for name, want := range map[string]Token{BotCredential: bot, AppCredential: app} {
		if got, err := ReadToken(dir, name); err != nil || got != want {
			t.Errorf("%s: %v", name, err)
		}
	}
	write(BotCredential, app.s) // the two swapped
	write(AppCredential, app.s+" x")
	for _, name := range []string{BotCredential, AppCredential} {
		if _, err := ReadToken(dir, name); !errors.Is(err, ErrConfig) || strings.Contains(err.Error(), app.s) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if s := fmt.Sprintf("%v %+v %#v %s %q", app, app, app, app, app); strings.Contains(s, app.s) {
		t.Error("a token prints itself")
	}
}

func TestNewNamesTheFolderItCannotUse(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	o := r.opts
	o.Config.HealthFile = filepath.Join(t.TempDir(), "none", "health.json")
	if _, err := New(o); !errors.Is(err, ErrHealthFolder) {
		t.Errorf("no health folder: %v", err)
	}
	o = r.opts
	o.Config.StateDir = filepath.Join(t.TempDir(), "none")
	if _, err := New(o); !errors.Is(err, ErrState) {
		t.Errorf("no state folder: %v", err)
	}
	if err := os.WriteFile(filepath.Join(r.opts.Config.StateDir, stateFile), []byte(`{"v":1,`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(r.opts); !errors.Is(err, ErrState) {
		t.Errorf("a broken state file: %v", err)
	}
	if os.Getuid() == 0 {
		return // root writes everywhere
	}
	ro := t.TempDir()
	if err := os.Chmod(ro, 0o500); err != nil {
		t.Fatal(err)
	}
	o = r.opts
	o.Config.StateDir = t.TempDir()
	o.Config.HealthFile = filepath.Join(ro, "health.json")
	if _, err := New(o); !errors.Is(err, ErrHealthFolder) {
		t.Errorf("a health folder that cannot be written: %v", err)
	}
}

func TestWhoami(t *testing.T) {
	t.Parallel()
	s := slacktest.New(t)
	who, err := Whoami(t.Context(), s.API(), Token{s.Bot})
	if err != nil || who.V != 1 || who.TeamID != team || who.BotUserID != "UBOT" || len(who.Scopes) != 1 || who.Scopes[0] != "chat:write" {
		t.Fatalf("%+v, %v", who, err)
	}
	_, err = Whoami(t.Context(), s.API(), Token{slacktest.Token("xoxb-other")})
	if e, ok := errors.AsType[*SlackError](err); !ok || e.Code != "invalid_auth" {
		t.Errorf("%v", err)
	}
	s.OnCall(func(w http.ResponseWriter, _ string, _ object) bool {
		reply(w, object{"ok": false, "error": "Hidden Words " + s.Bot})
		return true
	})
	if _, err = Whoami(t.Context(), s.API(), Token{s.Bot}); err == nil || strings.Contains(err.Error(), "Hidden") {
		t.Errorf("a code that is none: %v", err)
	}
}

func TestTheClientFollowsNoRedirectAndItsErrorsNameNoURL(t *testing.T) {
	t.Parallel()
	s := slacktest.New(t)
	s.OnCall(func(w http.ResponseWriter, _ string, _ object) bool {
		w.Header().Set("Location", s.API()+"auth.test?again")
		w.WriteHeader(http.StatusTemporaryRedirect)
		return true
	})
	if _, err := Whoami(t.Context(), s.API(), Token{s.Bot}); err == nil {
		t.Error("a redirect was followed")
	}
	if n := len(s.Made("auth.test")); n != 1 {
		t.Errorf("%d requests", n)
	}
	s.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	if _, err := Whoami(ctx, s.API(), Token{s.Bot}); err == nil || strings.Contains(err.Error(), "http") {
		t.Errorf("%v", err)
	}
}

func TestOnlyTheExactCgroupIsServes(t *testing.T) {
	t.Parallel()
	const own = "/user.slice/user-1234.slice/magnum-buttons.service"
	for cgroup, want := range map[string]bool{
		"0::" + own + "\n":       true,
		"0::" + own + "/child\n": false,
		"0::/user.slice/user-1234.slice/magnum-factory.service\n": false,
		"0::" + own + ".evil\n":                                   false,
		"0::" + own + " (deleted)\n":                              false,
		"0::" + own + "\n\n":                                      false,
		"0::" + own:                                               false,
		"0::/user.slice/user-1234.slice/user@1234.service/app.slice/magnum-buttons.service\n": false,
		"0::/user.slice/user-1234.slice/user@1234.service" + own + "\n":                       false,
		"0::/system.slice/magnum-buttons.service\n":                                           false,
		"1:name=systemd:" + own + "\n":                                                        false,
		"1:name=systemd:" + own + "\n0::/system.slice/cron.service\n":                         false,
		"0::/system.slice/cron.service\n0::" + own + "\n":                                     false,
		"": false,
	} {
		if got := isCgroup(cgroup, own); got != want {
			t.Errorf("%q: %v", cgroup, got)
		}
	}
}

func TestTheConfiguredCgroupIsAServiceTheAccountCannotMake(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]bool{
		"/user.slice/user-1234.slice/magnum-buttons.service":                             true,
		"/system.slice/magnum-buttons.service":                                           true,
		"user.slice/magnum-buttons.service":                                              false,
		"/user.slice/../magnum-buttons.service":                                          false,
		"/user.slice//magnum-buttons.service":                                            false,
		"/user.slice/user-1234.slice":                                                    false,
		"/user.slice/magnum-buttons.service/":                                            false,
		"/user.slice/magnum-buttons.service (deleted)":                                   false,
		"/user.slice/a b/magnum-buttons.service":                                         false,
		"/user.slice/user-1234.slice/user@1234.service":                                  false,
		"/user.slice/user-1234.slice/user@1234.service/app.slice/magnum-buttons.service": false,
		"/": false, "/.service": false, "": false,
	} {
		if got := cgroupOK(path); got != want {
			t.Errorf("%q: %v", path, got)
		}
	}
}

func option(label string) *take {
	return &take{Key: "factory/7", Shown: 3, Label: label, Group: buttonwire.GroupOption, Take: buttonwire.Take{User: user, At: time.Unix(1700000000, 0)}}
}

func TestAnOutcomeStaysWhateverComesAfterIt(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	r := &record{Wait: aWait(), Phase: phaseOpen}
	r.settle(option("Keep it"), buttonwire.Result{State: buttonwire.StateDone, Words: "Done."}, false, now)
	want := *r
	for _, s := range []buttonwire.State{
		buttonwire.StateRunning, buttonwire.StateUsed, buttonwire.StateStale, buttonwire.StateRefused, buttonwire.StateUnknown, buttonwire.StateDone,
	} {
		shown := r.settle(option("Rename it"), buttonwire.Result{State: s, Words: "Late.", Receipt: "r"}, false, now.Add(time.Hour))
		if r.Phase != want.Phase || r.Note != want.Note || r.Chose != want.Chose || r.Gen != want.Gen {
			t.Errorf("after a late %s: %+v", s, r)
		}
		if shown != (s == buttonwire.StateRunning) { // it has no outcome yet
			t.Errorf("a late %s: shown %v", s, shown)
		}
	}
}

func TestAnAnswerOnItsWayKeepsTheCardWhenAnotherOneEnds(t *testing.T) {
	t.Parallel()
	for _, s := range []buttonwire.State{buttonwire.StateUsed, buttonwire.StateStale, buttonwire.StateRefused, buttonwire.StateUnknown} {
		r := &record{Wait: aWait(), Phase: phaseWorking, Note: "Working on it."}
		if r.settle(option("Keep it"), buttonwire.Result{State: s, Words: "No."}, true, time.Now()) || r.Phase != phaseWorking || r.Note != "Working on it." {
			t.Errorf("%s: %+v", s, r)
		}
	}
}

// The labels of two options can be the same: the number that serve gives is what tells them apart.
func TestAButtonShowsTheNumberOfTheOptionItAnswers(t *testing.T) {
	t.Parallel()
	for _, n := range []int{2, 7} { // buttons, a menu
		w := aWait()
		w.Options, w.Offers = nil, nil
		for i := range n {
			w.Options = append(w.Options, buttonwire.Option{Label: "The same words", Recommended: i == 1})
			w.Offers = append(w.Offers, buttonwire.Offer{ID: offerID(fmt.Sprint("o", i+1)), Label: "The same words", Group: buttonwire.GroupOption, Number: i + 1})
		}
		w.Offers[0], w.Offers[1] = w.Offers[1], w.Offers[0] // the recommended one is first
		_, blocks := render(&record{Wait: w, Phase: phaseOpen}, "n1")
		got := map[string]string{}
		for _, e := range blocks[len(blocks)-1]["elements"].([]object) {
			els, _ := e["options"].([]object)
			if els == nil {
				els = []object{e}
			}
			for _, o := range els {
				got[o["value"].(string)] = str(o, "text", "text")
			}
		}
		for i := range n {
			if want := fmt.Sprintf("%d. The same words", i+1); got[offerID(fmt.Sprint("o", i+1))] != want {
				t.Errorf("%d options: the offer of option %d says %q", n, i+1, got[offerID(fmt.Sprint("o", i+1))])
			}
		}
	}
}

func TestALinkThatIsTooLongForSlackIsLeftOut(t *testing.T) {
	t.Parallel()
	w := aWait()
	w.Link = "https://example.com/?" + strings.Repeat("&", 700)
	_, blocks := render(&record{Wait: w, Phase: phaseOpen}, "n1")
	for _, b := range blocks[:2] {
		checkBlock(t, b, map[string]bool{})
	}
	if s := jsonOf(blocks[:2]); !strings.Contains(s, "EX-7 the export") || !strings.Contains(s, "Since ") || strings.Contains(s, "|Open>") {
		t.Errorf("the head: %.200s", s)
	}
}

func TestWhatOthersWroteHasNoStyle(t *testing.T) {
	t.Parallel()
	const marked = "keep ~old~ and *new*"
	w := aWait()
	w.Title, w.Kind, w.Question, w.Context, w.Options[0].Label, w.Options[0].Means = marked, marked, marked, marked, marked, marked
	r := &record{Wait: w, Phase: phaseOpen, Note: marked}
	_, open := render(r, "n1")
	r.Phase, r.Chose = phaseClosed, marked
	_, closed := render(r, "n1")
	view := form(&w, "{}")
	n := 0
	for _, b := range append(append(open, closed...), view["blocks"].([]block)...) {
		for _, x := range texts([]block{b}) {
			if s, _ := x["text"].(string); strings.Contains(s, "~old~") {
				if n++; x["type"] != "plain_text" {
					t.Errorf("a %v: %s", x["type"], s)
				}
			}
		}
	}
	if n < 8 {
		t.Errorf("%d texts", n)
	}
}

func TestACardWhoseLastEditIsOpenIsNeverForgotten(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	s := &state{}
	card := func(key string, shown int, closed time.Time) *record {
		w := aWait()
		w.Key = key
		return &record{Wait: w, Phase: phaseClosed, Gen: 2, ClosedAt: closed, Messages: []message{{ID: key, TS: "1.1", Gen: shown}}}
	}
	s.Records = append(s.Records, card("old", 1, now.Add(-30*24*time.Hour)))
	for i := range maxClosed + 5 {
		s.Records = append(s.Records, card(fmt.Sprint("k", i), 1, now))
	}
	s.prune(now)
	if len(s.Records) != maxClosed+6 {
		t.Fatalf("%d cards left while Slack takes no edit", len(s.Records))
	}
	if open := s.open(); len(open) != maxClosed+6 || open[0] != (buttonwire.Card{Key: "old", Revision: 3}) {
		t.Errorf("%d cards named to serve", len(open))
	}
	for _, r := range s.Records {
		r.Messages[0].Gen = 2
	}
	s.prune(now)
	if len(s.Records) != maxClosed || s.newest("old") != nil {
		t.Errorf("%d cards left after the edits", len(s.Records))
	}
}

func TestServeHearsOfAtMostWhatTheProtocolAllows(t *testing.T) {
	t.Parallel()
	s := &state{}
	for i := range buttonwire.MaxOpen + 20 {
		w := aWait()
		w.Key = fmt.Sprint("k", i)
		r := &record{Wait: w, Phase: phaseClosed, Gen: 2, Messages: []message{{ID: w.Key, TS: "1.1", Gen: 1}}}
		if i >= buttonwire.MaxOpen {
			r.Phase = phaseOpen
		}
		s.Records = append(s.Records, r)
	}
	open := s.open()
	if len(open) != buttonwire.MaxOpen || open[0].Key != fmt.Sprint("k", buttonwire.MaxOpen) {
		t.Errorf("%d cards, the first is %q: a card that takes an answer comes first", len(open), open[0].Key)
	}
}

// Slack runs the lines of one plain text together, so each option is a block of its own.
func TestEachOptionIsABlockOfItsOwnAndOnlyInMagnumIsSaidOnce(t *testing.T) {
	t.Parallel()
	texts := func(w buttonwire.Wait) (out []string) {
		_, blocks := render(&record{Wait: w, Phase: phaseOpen}, "n1")
		for _, b := range blocks {
			if b["type"] == "section" {
				out = append(out, str(b, "text", "text"))
			}
		}
		return out[2:] // after the title and the question
	}
	some := aWait()
	some.Options[2].Recommended = true
	if got, want := texts(some), []string{"1. Keep it: both stay (recommended)", "2. Rename it", "3. Drop the task (recommended) (only in Magnum)"}; !slices.Equal(got, want) {
		t.Errorf("one option only in Magnum: %q, want %q", got, want)
	}
	all := aWait()
	all.Options = []buttonwire.Option{{Label: "EX-1 the export", Recommended: true, OnlyInMagnum: true}, {Label: "EX-2 the import", OnlyInMagnum: true}}
	all.Offers = all.Offers[3:]
	if got, want := texts(all), []string{"1. EX-1 the export (recommended)", "2. EX-2 the import", "Answer this one in Magnum."}; !slices.Equal(got, want) {
		t.Errorf("all options only in Magnum: %q, want %q", got, want)
	}
	all.Context = "Answer in Magnum: this decides more than an answer."
	if got, want := texts(all), []string{"1. EX-1 the export (recommended)", "2. EX-2 the import"}; !slices.Equal(got, want) {
		t.Errorf("its context says where to answer already: %q, want %q", got, want)
	}
	all.Offers, all.Context = aWait().Offers[2:], ""
	if got, want := texts(all), []string{"1. EX-1 the export (recommended)", "2. EX-2 the import", "These options are only in Magnum."}; !slices.Equal(got, want) {
		t.Errorf("all options only in Magnum, with the form: %q, want %q", got, want)
	}
}

// The alerts page stays silent for a wait the health file names, so only a question somebody can answer counts.
func TestTheHealthFileNamesOnlyAQuestionTheMessageShowsWithItsButtons(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		change func(r *record)
		want   int
	}{
		"as posted":                            {func(*record) {}, 1},
		"another revision, not shown yet":      {func(r *record) { r.Wait.Revision++ }, 0},
		"the next question, not shown yet":     {func(r *record) { r.Wait.Revision++; r.Wait.AskedRevision++ }, 0},
		"a click runs":                         {func(r *record) { r.Phase = phaseWorking }, 0},
		"closed":                               {func(r *record) { r.Phase = phaseClosed }, 0},
		"open again, the buttons not back yet": {func(r *record) { r.Messages[0].Buttons = false }, 0},
		"deleted":                              {func(r *record) { r.Messages[0].Gone = true }, 0},
		"no answer from Slack yet":             {func(r *record) { r.Messages[0].TS = "" }, 0},
	} {
		r := &record{Wait: aWait(), Phase: phaseOpen, Messages: []message{{ID: "n", TS: "1.1", Revision: 3, Asked: 12, Buttons: true}}}
		c.change(r)
		h := (&Bridge{st: &state{Records: []*record{r}}}).health()
		if len(h.Posted) != c.want || (c.want == 1 && h.Posted[0].Revision != 12) {
			t.Errorf("%s: %+v", name, h.Posted)
		}
	}
}

func TestAWaitWithoutAButtonIsNotInTheHealthFile(t *testing.T) {
	t.Parallel()
	w := aWait()
	w.Offers = nil
	r := newRig(t, w).run()
	r.serve.told(buttonwire.Posted{Key: "factory/7", Revision: 3, Channel: channel, TS: r.slack.Message(0)})
	r.healthIs(HealthOK)
	never(t, "a wait that nobody can answer in Slack counts as posted", func() bool { return len(r.health().Posted) > 0 })
}

func TestSayHelloPostsOnceAndGivesTheChannelsID(t *testing.T) {
	t.Parallel()
	s := slacktest.New(t)
	for _, ch := range []string{"#magnum-page", "magnum_page2", channel} {
		g, err := SayHello(t.Context(), s.API(), Token{s.Bot}, ch)
		if err != nil || g.V != 1 || g.ChannelID != channel || !buttonwire.IsTS(g.TS) {
			t.Errorf("%s: %+v, %v", ch, g, err)
		}
	}
	posts := s.Made("chat.postMessage")
	if len(posts) != 3 || posts[0]["channel"] != "#magnum-page" || posts[0]["text"] != "Magnum is connected." {
		t.Errorf("%v", posts)
	}
	for _, ch := range []string{"", "#", "Magnum", "a b", "<!channel>", "U0EXAMPLE", "##x", strings.Repeat("a", 81), "#" + channel} {
		if _, err := SayHello(t.Context(), s.API(), Token{s.Bot}, ch); !errors.Is(err, ErrChannelName) {
			t.Errorf("%q: %v", ch, err)
		}
	}
	if n := len(s.Made("chat.postMessage")); n != 3 {
		t.Errorf("%d posts", n)
	}
}

func TestSayHelloNeverPostsAgainAfterAnUnknownResult(t *testing.T) {
	t.Parallel()
	for name, answer := range map[string]func(w http.ResponseWriter){
		"a fault of Slack": func(w http.ResponseWriter) { reply(w, object{"ok": false, "error": "internal_error"}) },
		"no answer":        func(http.ResponseWriter) { panic(http.ErrAbortHandler) },
		"a gateway's page": func(w http.ResponseWriter) { w.WriteHeader(http.StatusBadGateway) },
		"no channel":       func(w http.ResponseWriter) { reply(w, object{"ok": true, "ts": "1.1", "channel": "#x"}) },
	} {
		s := slacktest.New(t)
		s.OnCall(func(w http.ResponseWriter, _ string, _ object) bool { answer(w); return true })
		if _, err := SayHello(t.Context(), s.API(), Token{s.Bot}, "magnum"); !errors.Is(err, ErrMaybePosted) {
			t.Errorf("%s: %v", name, err)
		}
		if n := len(s.Made("chat.postMessage")); n != 1 {
			t.Errorf("%s: %d posts", name, n)
		}
	}
	s := slacktest.New(t)
	s.Close()
	if _, err := SayHello(t.Context(), s.API(), Token{s.Bot}, "magnum"); err == nil || errors.Is(err, ErrMaybePosted) {
		t.Errorf("a request that was not sent: %v", err)
	}
}

func settled() *state {
	w := aWait()
	r := &record{Wait: w, Phase: phaseClosed, Gen: 2, Note: "Done.", ClosedAt: time.Now(), Messages: []message{{ID: "a", TS: "1.1", Gen: 2, Revision: 3}}}
	return &state{V: stateVersion, Records: []*record{r}}
}

func TestASettledCardKeepsOnlyWhatALateClickNeeds(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		do   func(*state)
		keep bool
	}{
		"settled":                  {func(*state) {}, false},
		"its last edit is open":    {func(s *state) { s.Records[0].Messages[0].Gen = 1 }, true},
		"an answer is on its way":  {func(s *state) { s.Takes = []*take{option("Keep it")} }, true},
		"the question still waits": {func(s *state) { s.Records[0].Phase = phaseOpen }, true},
	} {
		s := settled()
		c.do(s)
		dir := t.TempDir()
		if err := s.save(dir); err != nil {
			t.Fatal(err)
		}
		got, err := loadState(dir)
		if err != nil {
			t.Fatal(err)
		}
		r := got.Records[0]
		if kept := r.Wait.Question != "" && len(r.Wait.Offers) > 0; kept != c.keep {
			t.Errorf("%s: the question is kept: %v", name, kept)
		}
		if r.Wait.Key != "factory/7" || r.Wait.Revision != 3 || r.Wait.Title == "" || r.Note != "Done." || len(r.Messages) != 1 {
			t.Errorf("%s: %+v", name, r)
		}
	}
	s := settled()
	if err := s.save(t.TempDir()); err != nil {
		t.Fatal(err)
	}
	_, blocks := render(s.Records[0], "a") // a copy that Slack kept from magnum-slack may still turn up
	for _, b := range blocks {
		checkBlock(t, b, map[string]bool{})
	}
}

func TestAStateThatCouldNotBeReadBackIsNotWritten(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	s := settled()
	if err := s.save(dir); err != nil {
		t.Fatal(err)
	}
	s.Records[0].Note = strings.Repeat("x", maxState)
	if err := s.save(dir); err == nil {
		t.Error("it was written")
	}
	if got, err := loadState(dir); err != nil || got.Records[0].Note != "Done." {
		t.Errorf("the last good state: %v", err)
	}
}

func TestAnotherProgramsFileIsNoState(t *testing.T) {
	t.Parallel()
	for _, s := range []string{`{"v":1,"program":"magnum-slack","state":"ok","posted":[]}`, `{"v":1}`, `{"v":1,"records":null}`, `{"records":[]}`, `{}`, `null`} {
		dir := t.TempDir()
		file := filepath.Join(dir, stateFile)
		if err := os.WriteFile(file, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := loadState(dir); err == nil {
			t.Errorf("%s was taken for an empty state", s)
		}
		if b, _ := os.ReadFile(file); string(b) != s {
			t.Errorf("%s was replaced", s)
		}
	}
}

// The process can end between serve's answer and its record.
func TestAClickReadAtTheStartMayHaveReachedServe(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.serve.stop()
	s := &state{V: stateVersion, Home: home{Team: team, Channel: channel}, Records: []*record{{Wait: aWait(), Phase: phaseWorking, Gen: 1, Messages: []message{{ID: "a", TS: "1700000000.000001", Gen: 1, Revision: 3}}}}}
	k := option("Keep it")
	k.Take.Offer, k.Take.Team, k.Take.Envelope, k.Take.Channel, k.Take.TS = offerID("keep"), team, "env-1", channel, "1700000000.000001"
	s.Takes = []*take{k}
	if err := s.save(r.opts.Config.StateDir); err != nil {
		t.Fatal(err)
	}
	r.run()
	eventually(t, "the end of the click", func() bool { return strings.Contains(r.state(), "its result is not known") })
}

func TestTheCardNamesWhoeverAnswered(t *testing.T) {
	t.Parallel()
	k := option("1. Keep it")
	k.Take.User = "U0BEFORE" // the configuration names another user since
	r := &record{Wait: aWait(), Phase: phaseWorking}
	r.settle(k, buttonwire.Result{State: buttonwire.StateDone, Words: "Done."}, false, time.Now())
	if _, blocks := render(r, "n1"); !strings.Contains(jsonOf(blocks), "<@U0BEFORE> chose") {
		t.Errorf("the card: %s", jsonOf(blocks))
	}
}

func TestAStateHalfWrittenLeavesAtTheStart(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	dir := r.opts.Config.StateDir
	if err := os.WriteFile(filepath.Join(dir, "."+stateFile+".tmp-DEADBEEF"), []byte("typed words"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := New(r.opts); err != nil {
		t.Fatal(err)
	}
	if e, _ := os.ReadDir(dir); len(e) != 1 {
		t.Errorf("the folder holds %v", e)
	}
}

func TestSlacksWaitIsHonouredInFull(t *testing.T) {
	t.Parallel()
	for s, want := range map[string]time.Duration{"7200": 2 * time.Hour, "9223372036854775807": 292 * 365 * 24 * time.Hour} {
		if got := retryAfter(http.Header{"Retry-After": {s}}); got < want {
			t.Errorf("Retry-After %s: %s", s, got)
		}
	}
	// Two calls at once: the shorter wait comes last.
	r := newRig(t)
	b, err := New(r.opts)
	if err != nil {
		t.Fatal(err)
	}
	first, second := make(chan struct{}), make(chan struct{})
	r.slack.OnCall(func(w http.ResponseWriter, _ string, body object) bool {
		wait := "7200"
		if body["n"] == "short" {
			close(second)
			<-first
			wait = "1"
		} else {
			<-second
		}
		w.Header().Set("Retry-After", wait)
		w.WriteHeader(http.StatusTooManyRequests)
		return true
	})
	short := make(chan struct{})
	go func() {
		defer close(short)
		_, _ = b.call(t.Context(), methodUpdate, r.opts.Bot, object{"n": "short"})
	}()
	_, _ = b.call(t.Context(), methodUpdate, r.opts.Bot, object{"n": "long"})
	close(first)
	<-short
	if left := time.Until(b.until[methodUpdate]); left < time.Hour {
		t.Errorf("the next call goes in %s", left)
	}
}

// cardText is what a person reads of a message: a line for each text, and the buttons in brackets.
func cardText(blocks []block) string {
	var out []string
	for _, b := range blocks {
		if s := str(b, "text", "text"); s != "" {
			out = append(out, s)
		}
		els, _ := b["elements"].([]block)
		var buttons []string
		for _, e := range els {
			if s, ok := e["text"].(string); ok {
				out = append(out, s)
			} else {
				buttons = append(buttons, "["+str(e, "text", "text")+"]")
			}
		}
		if len(buttons) > 0 {
			out = append(out, strings.Join(buttons, " "))
		}
	}
	return strings.Join(out, "\n")
}

// A wait without options and with one offer of number 0: the go-on of a task. The first magnum-slack shows it so too.
func goOnWait() buttonwire.Wait {
	return buttonwire.Wait{Key: "7", Revision: 5, Title: "EX-7: Coupon <expiry>", Link: "https://example.com/EX-7", Kind: "waits for your go-on",
		Question: "the plan <!channel> is missing", Context: "It waits at the stage “coding”. “Go on” runs that stage again.", Since: time.Unix(1700000000, 0).UTC(),
		Offers: []buttonwire.Offer{{ID: offerID("go"), Label: "Go on", Style: buttonwire.StylePrimary, Group: buttonwire.GroupOption},
			{ID: offerID("r1"), Label: "Remind me in 1 hour", Group: buttonwire.GroupRemind}}}
}

func TestAGoOnIsACardWithOnePlainButton(t *testing.T) {
	t.Parallel()
	r := &record{Wait: goOnWait(), Phase: phaseOpen}
	text, blocks := render(r, "n1")
	want := `EX-7: Coupon <expiry>
waits for your go-on
Since <!date^1700000000^{date_short_pretty} {time}|2023-11-14 22:13 UTC> · <https://example.com/EX-7|Open>
the plan <!channel> is missing
It waits at the stage “coding”. “Go on” runs that stage again.
[Go on]
[Remind me in 1 hour]`
	if got := cardText(blocks); got != want {
		t.Errorf("the card is\n%s\nwant\n%s", got, want)
	}
	if strings.Contains(text, "<!channel>") {
		t.Errorf("the notification calls the channel: %s", text)
	}
	ids := map[string]bool{}
	for _, b := range blocks {
		checkBlock(t, b, ids)
	}
	click := &take{Take: buttonwire.Take{User: user, At: time.Unix(1700000100, 0)}, Group: buttonwire.GroupOption, Label: "Go on"}
	r.settle(click, buttonwire.Result{State: buttonwire.StateDone, Words: "Magnum let the task go on."}, false, time.Now())
	if _, blocks = render(r, "n1"); !strings.HasSuffix(cardText(blocks), "chose, <!date^1700000100^{date_short_pretty} {time}|2023-11-14 22:15 UTC>:\n“Go on”\nMagnum let the task go on.") {
		t.Errorf("after the click the card is\n%s", cardText(blocks))
	}
}

// A PR that may be reviewed again: a card with one plain button too.
func TestAReviewAgainIsACardWithOnePlainButton(t *testing.T) {
	t.Parallel()
	r := &record{Phase: phaseOpen, Wait: buttonwire.Wait{Key: "example/shop#7", Revision: 5, Title: "example/shop#7: “Coupon <expiry>”",
		Link: "https://github.com/example/shop/pull/7", Kind: "needs your attention", Question: "Its judge posted no review.",
		Context: "It is at commit 0123456. “Review again” starts an ordinary review of that commit, which posts on the PR as always. A newer commit ends it, but a judge that has its prompt by then may still finish its review of the old one.",
		Since:   time.Unix(1700000000, 0).UTC(), Offers: []buttonwire.Offer{{ID: offerID("again"), Label: "Review again", Style: buttonwire.StylePrimary, Group: buttonwire.GroupOption},
			{ID: offerID("r1"), Label: "Remind me in 1 hour", Group: buttonwire.GroupRemind}}}}
	_, blocks := render(r, "n1")
	want := `example/shop#7: “Coupon <expiry>”
needs your attention
Since <!date^1700000000^{date_short_pretty} {time}|2023-11-14 22:13 UTC> · <https://github.com/example/shop/pull/7|Open>
Its judge posted no review.
It is at commit 0123456. “Review again” starts an ordinary review of that commit, which posts on the PR as always. A newer commit ends it, but a judge that has its prompt by then may still finish its review of the old one.
[Review again]
[Remind me in 1 hour]`
	if got := cardText(blocks); got != want {
		t.Errorf("the card is\n%s\nwant\n%s", got, want)
	}
	ids := map[string]bool{}
	for _, b := range blocks {
		checkBlock(t, b, ids)
	}
	click := &take{Take: buttonwire.Take{User: user, At: time.Unix(1700000100, 0)}, Group: buttonwire.GroupOption, Label: "Review again"}
	r.settle(click, buttonwire.Result{State: buttonwire.StateDone, Words: "Magnum put a review of commit 0123456 in line."}, false, time.Now())
	if _, blocks = render(r, "n1"); !strings.HasSuffix(cardText(blocks), ":\n“Review again”\nMagnum put a review of commit 0123456 in line.") {
		t.Errorf("after the click the card is\n%s", cardText(blocks))
	}
}
