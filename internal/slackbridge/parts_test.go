package slackbridge

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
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
	text, blocks := render(rec, "n1", user)
	s := jsonOf(blocks) + text
	for _, x := range []string{"<!channel", "<@U0ALICE", "<https://evil", "&amp;lt;", `\u0007`, `\u001b`, "\u202e", `\r`} {
		if strings.Contains(s, x) {
			t.Errorf("the message holds %q", x)
		}
	}
	if !strings.Contains(s, "&lt;!channel&gt;") || !strings.Contains(s, "&amp;") {
		t.Errorf("the text is gone: %s", s)
	}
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
	text, blocks := render(&record{Wait: w, Phase: phaseOpen, Note: strings.Repeat("&", buttonwire.MaxWords)}, "n1", user)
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
		if i := strings.LastIndex(s, "&"); i >= 0 && !strings.Contains(s[i:], ";") {
			t.Errorf("%s of a %s ends in half an entity", what, b["type"])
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
		`"C0EXAMPLE"`: `"#general"`, `/var/lib/magnum-slack"`: `state"`, `health.json"`: `"`, `"team"`: `"teem"`, `}`: `} {}`,
	} {
		if _, err := LoadConfig(write(strings.Replace(good, from, to, 1), 0o644), uid); !errors.Is(err, ErrConfig) {
			t.Errorf("%s -> %s: %v", from, to, err)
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
		w.Header().Set("Location", s.API() + "auth.test?again")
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

func TestAnOutcomeStaysWhateverComesAfterIt(t *testing.T) {
	t.Parallel()
	now := time.Unix(1700000000, 0)
	keep := buttonwire.Offer{Label: "Keep it", Group: buttonwire.GroupOption}
	running := buttonwire.Result{State: buttonwire.StateRunning, Words: "Working on it.", Receipt: "r-1"}
	r := &record{Wait: aWait(), Phase: phaseOpen}
	r.settle(3, keep, running, now)
	r.ended(buttonwire.Result{State: buttonwire.StateDone, Words: "Done."}, now)
	want := *r
	for _, late := range []buttonwire.Result{
		running, {State: buttonwire.StateUsed, Words: "Used."}, {State: buttonwire.StateRefused, Words: "No."}, {State: buttonwire.StateDone, Words: "Again."},
	} {
		r.settle(3, buttonwire.Offer{Label: "Rename it", Group: buttonwire.GroupOption}, late, now.Add(time.Hour))
		if r.Phase != want.Phase || r.Note != want.Note || r.Chose != want.Chose || r.Gen != want.Gen || r.Receipt != "" {
			t.Errorf("after a late %s: %+v", late.State, r)
		}
	}
}

func TestAnOutcomeOfTheLastQuestionLeavesTheNextOneOpen(t *testing.T) {
	t.Parallel()
	s := &state{Records: []*record{{Wait: aWait(), Phase: phaseOpen, Messages: []message{{ID: "n", TS: "1.1"}}}}}
	next := aWait()
	next.Revision = 4
	s.take(buttonwire.List{Waits: []buttonwire.Wait{next}}, time.Now())
	r := s.newest("factory/7")
	r.settle(3, aWait().Offers[0], buttonwire.Result{State: buttonwire.StateDone, Words: "Done."}, time.Now())
	if r.Phase != phaseOpen || r.Chose != "" || !strings.Contains(r.Note, "Done.") {
		t.Errorf("%+v", r)
	}
}

func TestARecommendedOptionThatIsOnlyInMagnumSaysBoth(t *testing.T) {
	t.Parallel()
	w := aWait()
	w.Options = []buttonwire.Option{{Label: "Drop the task", Recommended: true, OnlyInMagnum: true}}
	if _, blocks := render(&record{Wait: w, Phase: phaseOpen}, "n1", user); !strings.Contains(jsonOf(blocks), "Drop the task (recommended) (only in magnum)") {
		t.Errorf("%s", jsonOf(blocks))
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
		"another revision, the same question":  {func(r *record) { r.Wait.Revision++ }, 1},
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
	if len(posts) != 3 || posts[0]["channel"] != "#magnum-page" || posts[0]["text"] != "magnum is connected." {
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
