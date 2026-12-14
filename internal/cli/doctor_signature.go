package cli

// doctor's check of bin/magnum's code signature against where the daemons'
// work is. macOS asks each program for "Removable Volumes" access and keys
// the grant on the program's signature. `make build` signs bin/magnum with
// the keychain's code-signing identity SIGN_IDENTITY (default "magnum local
// signing"), and a build signed with a valid identity keeps the grant
// across rebuilds. A build left ad hoc (no identity in the keychain: the Go
// linker signs by the binary's hash), or signed with an identity that is
// not valid for code signing (2026-12-04: a certificate not trusted for
// it, CSSMERR_TP_NOT_TRUSTED), is a new program to macOS at each rebuild,
// asked again, and until someone answers every open() of the daemons on the
// volume blocks (that morning: two hours). With a slot or a factory copy on
// such a volume, either case warns and names its fix. Doctor only reads:
// `codesign -dvv` and `security find-identity`; it never signs, imports or
// trusts anything.

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/stall"
	"github.com/zhuravel/magnum/internal/textx"
)

// codesignPath and securityPath are the system's codesign and security,
// never resolved through PATH.
const (
	codesignPath = "/usr/bin/codesign"
	securityPath = "/usr/bin/security"
)

// signIdentity is the identity `make build` signs with by default (the
// Makefile's SIGN_IDENTITY).
const signIdentity = "magnum local signing"

// makeIdentityFix is the fix of a build with no valid identity to sign
// with: make one, or import one, as the README's Development section says,
// and trust it for code signing, which neither does by itself (a
// certificate that is not trusted for it keeps no grant: 2026-12-04).
var makeIdentityFix = "make the code-signing identity `make build` signs with (SIGN_IDENTITY, default \"" + signIdentity + "\"): " +
	"a self-signed certificate of type Code Signing with that name in Keychain Access (Certificate Assistant), " +
	"or `security import <file>.p12 -T /usr/bin/codesign`; then " + trustStep(signIdentity) + "; then `make build`, " +
	"`magnum daemon-restart --drain` and `magnum factory install --drain`, and allow magnum once more when macOS asks"

// trustStep is how you trust the certificate of the identity name for code
// signing: exported to a temporary file, trusted with add-trusted-cert,
// which asks for your password once, and the file removed.
func trustStep(name string) string {
	return "trust its certificate for code signing (it asks for your password once): " +
		"`f=$(mktemp) && security find-certificate -c \"" + name + "\" -p > \"$f\" && " +
		"security add-trusted-cert -p codeSign -k ~/Library/Keychains/login.keychain-db \"$f\"; rm -f \"$f\"` " +
		"(or in Keychain Access, the certificate's Get Info > Trust > Code Signing: Always Trust)"
}

// doctorSignature warns when the binary launchd runs keeps no grant of
// macOS's across rebuilds, and a configured slot or factory copy is on a
// volume other than the boot volume: it is signed ad hoc (or not at all),
// or with an identity the keychain does not hold as a valid code-signing
// identity. It reads the signature with `codesign -dvv`, the identities
// with `security find-identity -p codesigning` (both display only) and the
// volumes from the mount table (doctorDeps.Volumes), never opening one.
// Off macOS it is a SKIP that runs nothing: the signatures and the grants
// are macOS's.
func doctorSignature(ctx context.Context, d doctorDeps) []doctorCheck {
	const name = "signature"
	if !execx.OnMac() {
		return []doctorCheck{doctorSkipped(name, "code signatures and the volume access a rebuild can lose are macOS's: this system asks no program for access")}
	}
	vols := d.volumes(append(d.Config.ReviewWorkPaths(), d.Config.FactoryWorkPaths()...))
	if len(vols) == 0 {
		return []doctorCheck{doctorOK(name, "no slot or factory copy is on a volume other than the boot volume: a rebuild needs no new access grant")}
	}
	bin := d.Layout.Binary()
	if d.Run == nil {
		return []doctorCheck{doctorSkipped(name, "cannot read the code signature of "+bin+": no runner")}
	}
	res, err := d.Run.Run(ctx, execx.Cmd{Name: codesignPath, Args: []string{"-dvv", bin}, Timeout: 10 * time.Second, Label: "doctor"})
	out := string(res.Stderr) + string(res.Stdout) // codesign -dvv writes to stderr
	sig := codesignReads(out)
	switch {
	case sig.adhoc || (err != nil && strings.Contains(out, "not signed at all")) || (err == nil && sig.authority == ""):
		what := "ad-hoc signed"
		switch {
		case !sig.signed:
			what = "not signed"
		case !sig.adhoc:
			what = "signed with no identity"
		}
		return []doctorCheck{doctorWarned(name, bin+" is "+what+" and slots or copies are on "+strings.Join(vols, ", ")+": "+stall.Rebuild(vols), makeIdentityFix)}
	case err != nil:
		return []doctorCheck{doctorSkipped(name, "cannot read the code signature of "+bin+": "+firstLineOr(out, err))}
	}
	return []doctorCheck{doctorIdentity(ctx, d, bin, sig.authority, vols)}
}

// doctorIdentity is the signature check of bin, signed by authority: a
// PASS when the keychain holds it as a valid code-signing identity, else a
// WARN that says why it is not and how to make it one.
func doctorIdentity(ctx context.Context, d doctorDeps, bin, authority string, vols []string) doctorCheck {
	const name = "signature"
	res, err := d.Run.Run(ctx, execx.Cmd{Name: securityPath, Args: []string{"find-identity", "-p", "codesigning"}, Timeout: 10 * time.Second, Label: "doctor"})
	if err != nil {
		return doctorSkipped(name, "cannot list the keychain's code-signing identities: "+firstLineOr(string(res.Stderr)+string(res.Stdout), err))
	}
	on := strings.Join(vols, ", ")
	valid, seen, why := identityState(string(res.Stdout), authority)
	if valid {
		return doctorOK(name, bin+" is signed by \""+authority+"\", a valid code-signing identity: macOS keeps its access to "+on+" across rebuilds")
	}
	detail := bin + " is signed by \"" + authority + "\", which is not a valid code-signing identity in your keychain"
	fix := makeIdentityFix
	switch {
	case !seen:
		detail += " (the keychain holds no identity of that name)"
	case strings.Contains(why, "NOT_TRUSTED"):
		detail += " (" + why + ": its certificate is not trusted for code signing)"
		fix = trustStep(authority) + "; `magnum doctor` then passes, and macOS keeps your next answer across rebuilds. " +
			"This fits a self-signed certificate, as the identity the README makes is; for one a certificate authority " +
			"issued, install that authority's certificates instead"
	case why != "":
		detail += " (" + why + ")"
	}
	return doctorWarned(name, detail+" and slots or copies are on "+on+": "+stall.Rebuild(vols), fix)
}

// firstLineOr is out's first line, redacted, or err's text when out is
// empty.
func firstLineOr(out string, err error) string {
	if why := textx.FirstLine(execx.Redact(strings.TrimSpace(out))); why != "" {
		return why
	}
	return err.Error()
}

// codeSignature is what `codesign -dvv` shows of a binary's signature:
// whether it has one, whether it is ad hoc (Signature=adhoc, or the code
// directory's adhoc flag), and the leaf certificate's name (its first
// Authority line; none for an ad-hoc signature).
type codeSignature struct {
	signed, adhoc bool
	authority     string
}

// codesignReads reads `codesign -dvv`'s output.
func codesignReads(out string) codeSignature {
	var s codeSignature
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		switch {
		case line == "Signature=adhoc":
			s.signed, s.adhoc = true, true
		case strings.HasPrefix(line, "CodeDirectory ") && strings.Contains(line, "(adhoc"):
			s.signed, s.adhoc = true, true
		case strings.HasPrefix(line, "Authority="):
			s.signed = true
			if s.authority == "" {
				s.authority = strings.TrimPrefix(line, "Authority=")
			}
		case strings.HasPrefix(line, "CodeDirectory "):
			s.signed = true
		}
	}
	return s
}

// identityLine is one identity of `security find-identity`'s lists:
// `1) <SHA-1> "<name>"`, with the reason it is not valid after it in the
// list of matching identities (`(CSSMERR_TP_NOT_TRUSTED)`).
var identityLine = regexp.MustCompile(`^\d+\) [0-9A-Fa-f]+ "(.*)"(?: \((.+)\))?$`)

// identityState reads `security find-identity -p codesigning`'s output for
// the identity named name: valid when its "Valid identities only" list
// names it; seen when any list does; why is the reason its list of
// matching identities gives for one that is not valid ("" for none).
func identityState(out, name string) (valid, seen bool, why string) {
	inValid := false
	for line := range strings.Lines(out) {
		line = strings.TrimSpace(line)
		if line == "Valid identities only" {
			inValid = true
			continue
		}
		m := identityLine.FindStringSubmatch(line)
		if m == nil || m[1] != name {
			continue
		}
		if inValid {
			return true, true, ""
		}
		seen = true
		if why == "" {
			why = m[2]
		}
	}
	return false, seen, why
}

// volumes names the volumes other than the boot volume that ps are on
// (Volumes; none without it).
func (d doctorDeps) volumes(ps []string) []string {
	if d.Volumes != nil {
		return d.Volumes(ps)
	}
	return nil
}
