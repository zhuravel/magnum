package cli

import (
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// qaConfig has one repository whose copies run QA, with browser as
// [factory] browser.
func qaConfig(browser string) *config.Config {
	cfg := &config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/app", QA: &config.FactoryQA{}}}}}
	cfg.Factory.Browser = browser
	return cfg
}

// The browser group runs only while QA is on somewhere: off, it is one
// SKIP that runs nothing.
func TestDoctorSkipsTheBrowserWhileQAIsOff(t *testing.T) {
	d, f := toolsDeps(&config.Config{Factory: config.Factory{Repos: []config.FactoryRepo{{Repo: "example/app",
		Staging: []config.FactoryStaging{{Name: "void", Branch: "staging-void"}}}}}})
	cs := doctorBrowser(t.Context(), d)
	if len(cs) != 1 || cs[0].Name != "browser" || cs[0].Status != doctorSkip || len(f.Calls) != 0 {
		t.Fatalf("QA off = %+v (calls %v), want one SKIP that runs nothing", cs, f.Calls)
	}
}

// On macOS the factory's browser is found where the factory looks ([factory]
// browser here) and its version read, with no headless run; a [factory]
// browser that does not exist fails with the install as its fix.
func TestDoctorFindsTheFactorysBrowserAndReadsItsVersion(t *testing.T) {
	const chrome = "/opt/chrome/chrome"
	d, f := toolsDeps(qaConfig(chrome), execx.Rule{Prefix: []string{chrome, "--version"}, Result: out("Google Chrome 143.0.7499.40 \n")},
		execx.Rule{Prefix: []string{agentBrowser, "--version"}, Result: out("agent-browser 0.9.1\n")})
	d.Executable = func(p string) bool { return p == chrome }
	m := doctorByName(doctorBrowser(t.Context(), d))
	if c := m["browser"]; c.Status != doctorPass || !strings.Contains(c.Detail, "Google Chrome 143.0.7499.40 at /opt/chrome/chrome (QA of example/app)") {
		t.Errorf("browser = %+v", c)
	}
	if c := m["agent-browser"]; c.Status != doctorPass || !strings.Contains(c.Detail, "agent-browser 0.9.1 drives") {
		t.Errorf("agent-browser = %+v", c)
	}
	if _, ok := m["browser headless"]; ok || len(f.CallsWithPrefix(chrome)) != 1 {
		t.Errorf("on macOS doctor ran the browser %d times (checks %v), want its version alone", len(f.CallsWithPrefix(chrome)), m)
	}

	d.Executable = func(string) bool { return false }
	c := doctorByName(doctorBrowser(t.Context(), d))["browser"]
	if c.Status != doctorFail || !strings.Contains(c.Detail, "[factory] browser is /opt/chrome/chrome, which does not exist") ||
		!strings.Contains(c.Fix, "[factory] browser") {
		t.Errorf("a [factory] browser that is not there = %+v, want a FAIL", c)
	}
}

// Off macOS a Chrome on the factory unit's PATH is the factory's browser,
// run once headless with the walk's flags less its DevTools: a page printed
// passes; a Chrome that cannot start fails, naming the libraries. The QA
// walker's agent-browser is looked up on the unit's PATH too.
func TestDoctorRunsTheBrowserHeadlessOffMacOS(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	const chrome, walker = "/srv/chrome/google-chrome", "/srv/node/bin/agent-browser"
	cfg := qaConfig("")
	check := func(headless execx.Rule, executable ...string) (map[string]doctorCheck, *execx.Fake) {
		t.Helper()
		d, f := toolsDeps(cfg, execx.Rule{Prefix: []string{chrome, "--version"}, Result: out("Google Chrome 143.0.7499.40\n")}, headless,
			execx.Rule{Prefix: []string{agentBrowser}, Err: notFound(agentBrowser)},
			execx.Rule{Prefix: []string{walker, "--version"}, Result: out("agent-browser 0.9.1\n")})
		d.Executable = func(p string) bool { return slices.Contains(executable, p) }
		u := serverUnit(factoryUnitName(cfg), 88)
		u.Path = "/usr/bin:/srv/chrome:/srv/node/bin"
		doctorUnits(&d, u)
		return doctorByName(doctorBrowser(t.Context(), d)), f
	}
	page := execx.Rule{Prefix: []string{chrome, "--headless=new"}, Result: out("<html><head></head><body></body></html>\n")}
	m, f := check(page, chrome, walker)
	if c := m["browser"]; c.Status != doctorPass || !strings.Contains(c.Detail, chrome) {
		t.Errorf("browser on the unit's PATH = %+v", c)
	}
	if c := m["browser headless"]; c.Status != doctorPass {
		t.Errorf("browser headless = %+v", c)
	}
	runs := f.CallsWithPrefix(chrome, "--headless=new")
	if len(runs) != 1 || !slices.Contains(runs[0].Args, "--dump-dom") || slices.ContainsFunc(runs[0].Args, func(a string) bool {
		return strings.HasPrefix(a, "--remote-debugging-")
	}) {
		t.Errorf("headless runs = %+v, want one with --dump-dom and no DevTools", runs)
	}
	if c := m["agent-browser"]; c.Status != doctorPass || !strings.Contains(c.Detail, "at "+walker) {
		t.Errorf("agent-browser on the unit's PATH = %+v", c)
	}

	broken := execx.Rule{Prefix: []string{chrome, "--headless=new"}, Err: &execx.ExitError{Code: 127,
		Stderr: chrome + ": error while loading shared libraries: libnss3.so: cannot open shared object file"}}
	m, _ = check(broken, chrome)
	if c := m["browser headless"]; c.Status != doctorFail || !strings.Contains(c.Detail, "libnss3.so") || !strings.Contains(c.Fix, "libraries") {
		t.Errorf("a Chrome that cannot start = %+v, want a FAIL naming the libraries", c)
	}
	if c := m["agent-browser"]; c.Status != doctorFail || !strings.Contains(c.Detail, "neither doctor's nor the factory daemon's") ||
		!strings.Contains(c.Fix, "npm install -g agent-browser") {
		t.Errorf("no agent-browser = %+v, want a FAIL", c)
	}
	m, _ = check(page)
	if c := m["browser"]; c.Status != doctorFail || !strings.Contains(c.Fix, "google-chrome-stable") {
		t.Errorf("no Chrome = %+v, want a FAIL", c)
	}
}
