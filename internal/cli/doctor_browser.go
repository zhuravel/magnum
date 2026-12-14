package cli

// Doctor's checks of the browser the factory's QA runs: the Chrome it starts
// for a walk ([factory] browser, else the Mac's apps, else a Chrome on the
// PATH: factory.FindBrowser), its version, off macOS whether it runs
// headless here, and agent-browser, which the QA walker drives it with from
// its pane. They run only while QA is on somewhere: a [factory.repo.qa], or
// a staging env with QA.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/factory"
	"github.com/zhuravel/magnum/internal/textx"
)

// doctorHeadlessTimeout bounds the headless probe: a cold Chrome's start,
// one blank page, and its end.
const doctorHeadlessTimeout = 30 * time.Second

// agentBrowser is the CLI the QA walker drives the factory's Chrome with.
const agentBrowser = "agent-browser"

// doctorQAUsers names where QA is on: the repositories with a
// [factory.repo.qa], and the staging envs with QA (config.FactoryStaging.QAOn);
// none when no QA runs.
func doctorQAUsers(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	for _, r := range cfg.Factory.Repos {
		if r.QA != nil {
			out = append(out, r.Repo)
		}
		for _, s := range r.Staging {
			if s.QAOn() {
				out = append(out, r.Repo+" "+s.Name)
			}
		}
	}
	return out
}

// doctorBrowser is the group of the browser: the factory's Chrome, then
// agent-browser. While no QA runs it is one SKIP that runs nothing.
func doctorBrowser(ctx context.Context, d doctorDeps) []doctorCheck {
	users := doctorQAUsers(d.Config)
	if len(users) == 0 {
		return []doctorCheck{doctorSkipped("browser", "QA is off: no [factory.repo.qa] and no staging env with QA, so nothing starts a browser")}
	}
	who := "QA of " + strings.Join(users, ", ")
	return doctorParallel(ctx, d,
		func(ctx context.Context, d doctorDeps) []doctorCheck { return doctorChrome(ctx, d, who) },
		func(ctx context.Context, d doctorDeps) []doctorCheck { return doctorAgentBrowser(ctx, d, who) })
}

// doctorChrome finds the Chrome the factory starts where it looks
// (factory.FindBrowser: a name on doctor's PATH, else on the factory
// daemon's, doctorDaemonLookPath) and reads its version; off macOS it also
// runs it headless once (doctorHeadless).
func doctorChrome(ctx context.Context, d doctorDeps, who string) []doctorCheck {
	const name = "browser"
	isExec := d.Executable
	if isExec == nil {
		isExec = isExecutableFile
	}
	getenv := d.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	var daemon *daemonLook // the factory daemon's PATH, read once
	lookPath := func(file string) (string, error) {
		if at := lookInPATH(getenv("PATH"), file, isExec); at != "" {
			return at, nil
		}
		if daemon == nil {
			look := doctorDaemonLookPath(ctx, d, file)
			daemon = &look
			if look.at != "" {
				return look.at, nil
			}
		}
		if at := lookInPATH(daemon.path, file, isExec); at != "" {
			return at, nil
		}
		return "", exec.ErrNotFound
	}
	bin, err := factory.FindBrowser(d.Config.Factory.Browser, isExec, lookPath)
	if err != nil {
		return []doctorCheck{doctorFailed(name, err.Error()+" ("+who+")",
			"install Google Chrome (google-chrome-stable on Linux) or Chromium, or set [factory] browser to its binary")}
	}
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, bin, "--version")
	if err != nil {
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("the factory's browser is %s, but `--version` failed: %s (%s)", inspTilde(bin), err.Error(), who),
			"check that "+inspTilde(bin)+" is a Chrome or Chromium binary")}
	}
	label := strings.TrimSpace(textx.FirstLine(out))
	checks := []doctorCheck{doctorOK(name, fmt.Sprintf("%s at %s (%s)", textx.Clip(label, 80), inspTilde(bin), who))}
	if !execx.OnMac() {
		checks = append(checks, doctorHeadless(ctx, d, bin))
	}
	return checks
}

// doctorHeadless runs the factory's Chrome once off macOS, headless with the
// walk's flags (factory.HeadlessProbeArgs) and a profile of its own that is
// removed after, and asks it to print a blank page's DOM: a PASS when it
// does, a FAIL naming Chrome's first line when it cannot start (a missing
// library, no sandbox for root, too little shared memory).
func doctorHeadless(ctx context.Context, d doctorDeps, bin string) doctorCheck {
	const name = "browser headless"
	profile, err := os.MkdirTemp("", "magnum-doctor-chrome-")
	if err != nil {
		return doctorWarned(name, "cannot make a profile folder to run the browser headless: "+err.Error(), "")
	}
	defer os.RemoveAll(profile)
	out, err := doctorExec(ctx, d, doctorHeadlessTimeout, "", nil, bin, factory.HeadlessProbeArgs(profile)...)
	fix := "install the libraries Chrome needs (the google-chrome-stable package pulls them in), and run doctor as the account the factory runs as"
	if os.Geteuid() == 0 {
		fix = "run the factory and doctor as a user, not root: Chrome refuses root without --no-sandbox, which the factory never passes"
	}
	switch {
	case err != nil:
		return doctorFailed(name, fmt.Sprintf("%s does not run headless here: %s", inspTilde(bin), err.Error()), fix)
	case !strings.Contains(strings.ToLower(out), "<html"):
		return doctorFailed(name, fmt.Sprintf("%s ran headless but printed no page", inspTilde(bin)), fix)
	}
	return doctorOK(name, inspTilde(bin)+" runs headless here with the factory's flags")
}

// doctorAgentBrowser checks the CLI the QA walker drives the factory's
// Chrome with, as its pane finds it: on doctor's PATH, else the factory
// daemon's (the walker's pane puts the factory's shims before $PATH), and
// its version.
func doctorAgentBrowser(ctx context.Context, d doctorDeps, who string) []doctorCheck {
	const name = "agent-browser"
	fix := "install agent-browser (`npm install -g agent-browser`, or with mise) where the factory daemon's PATH finds it"
	bin := agentBrowser
	out, err := doctorExec(ctx, d, doctorToolTimeout, "", nil, bin, "--version")
	if errors.Is(err, exec.ErrNotFound) {
		look := doctorDaemonLookPath(ctx, d, agentBrowser)
		if look.at == "" {
			return []doctorCheck{doctorFailed(name, "agent-browser is on no PATH, neither doctor's nor the factory daemon's: the QA walker cannot drive the browser ("+
				who+")"+look.checked(), fix)}
		}
		bin = look.at
		out, err = doctorExec(ctx, d, doctorToolTimeout, "", nil, bin, "--version")
	}
	if err != nil {
		return []doctorCheck{doctorFailed(name, "`agent-browser --version` failed: "+err.Error()+" ("+who+")", fix)}
	}
	label := agentBrowser
	if v := textx.Version(textx.FirstLine(out)); v != "" {
		label += " " + v
	}
	if bin != agentBrowser {
		label += " at " + inspTilde(bin)
	}
	return []doctorCheck{doctorOK(name, label+" drives the factory's browser ("+who+")")}
}
