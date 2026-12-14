package cli

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// codesignAdhoc and codesignIdentity are what `codesign -dvv` writes (to
// stderr) for a binary the Go linker signed ad hoc, and for one `make
// build` signed with its SIGN_IDENTITY.
const (
	codesignAdhoc = "Executable=/x/bin/magnum\nIdentifier=a.out\nFormat=Mach-O thin (arm64)\n" +
		"CodeDirectory v=20400 size=14302 flags=0x20002(adhoc,linker-signed) hashes=444+0 location=embedded\n" +
		"Signature=adhoc\nInfo.plist=not bound\nTeamIdentifier=not set\n"
	codesignIdentity = "Executable=/x/bin/magnum\nIdentifier=zhuravel.magnum\nFormat=Mach-O thin (arm64)\n" +
		"CodeDirectory v=20400 size=131304 flags=0x0(none) hashes=4098+2 location=embedded\n" +
		"Signature size=1677\nAuthority=magnum local signing\nSigned Time=Dec 4, 2026 at 08:46:18\n" +
		"Info.plist=not bound\nTeamIdentifier=not set\n"
)

// What `security find-identity -p codesigning` writes for a keychain whose
// identity is valid, one whose certificate is not trusted for code signing,
// and one without it.
const (
	identitiesValid = "\nPolicy: Code Signing\n  Matching identities\n" +
		"  1) 0123456789ABCDEF0123456789ABCDEF01234567 \"magnum local signing\"\n     1 identities found\n\n" +
		"  Valid identities only\n  1) 0123456789ABCDEF0123456789ABCDEF01234567 \"magnum local signing\"\n" +
		"     1 valid identities found\n"
	identitiesUntrusted = "\nPolicy: Code Signing\n  Matching identities\n" +
		"  1) 0123456789ABCDEF0123456789ABCDEF01234567 \"magnum local signing\" (CSSMERR_TP_NOT_TRUSTED)\n" +
		"     1 identities found\n\n  Valid identities only\n     0 valid identities found\n"
	identitiesNone = "\nPolicy: Code Signing\n  Matching identities\n     0 identities found\n\n" +
		"  Valid identities only\n     0 valid identities found\n"
)

// signatureDoctor is doctor's deps for a pool whose slots are at slotPath
// and a factory repository whose copies are at copies, a fake codesign that
// answers out (code: its exit) for the layout's binary, a fake security
// that lists ids as the keychain's code-signing identities, and a volumes
// seam that names /Volumes/Work for a path under it.
func signatureDoctor(t *testing.T, slotPath, copies, out string, code int, ids string) (doctorDeps, *[][]string) {
	t.Helper()
	layout := paths.Layout{Home: t.TempDir()}
	cfg := &config.Config{Pools: []config.Pool{{Repo: "example/shop", SlotName: "review{n}", SlotPath: slotPath}}}
	cfg.Factory.Repos = []config.FactoryRepo{{Repo: "example/shop", Copies: copies}}
	run := &execx.Fake{Rules: []execx.Rule{
		{Prefix: []string{"/usr/bin/codesign", "-dvv", layout.Binary()}, Result: execx.Result{Code: code, Stderr: []byte(out)}},
		{Prefix: []string{"/usr/bin/security", "find-identity", "-p", "codesigning"}, Result: execx.Result{Stdout: []byte(ids)}},
	}}
	asked := &[][]string{}
	vols := func(ps []string) []string {
		*asked = append(*asked, slices.Clone(ps))
		for _, p := range ps {
			if strings.HasPrefix(p, "/Volumes/Work/") {
				return []string{"/Volumes/Work"}
			}
		}
		return nil
	}
	return doctorDeps{Config: cfg, Layout: layout, Run: run, Volumes: vols}, asked
}

// onlyReads fails t unless every command the check ran is codesign's or
// security's display of what is there: it never signs, imports or trusts.
func onlyReads(t *testing.T, d doctorDeps) {
	t.Helper()
	for _, c := range d.Run.(*execx.Fake).Calls {
		switch {
		case c.Mutates:
			t.Fatalf("%s mutates", c.String())
		case c.Name == "/usr/bin/codesign" && slices.Equal(c.Args[:1], []string{"-dvv"}):
		case c.Name == "/usr/bin/security" && slices.Equal(c.Args, []string{"find-identity", "-p", "codesigning"}):
		default:
			t.Fatalf("ran %s, want only codesign -dvv and security find-identity", c.String())
		}
	}
}

// trustFix fails t unless fix trusts the certificate of the identity name
// for code signing: exported with find-certificate to a temporary file,
// trusted with add-trusted-cert (your password, once), the file removed.
func trustFix(t *testing.T, fix, name string) {
	t.Helper()
	for _, w := range []string{"mktemp", `security find-certificate -c "` + name + `" -p > "$f"`,
		`security add-trusted-cert -p codeSign -k ~/Library/Keychains/login.keychain-db "$f"`, `rm -f "$f"`, "password"} {
		if !strings.Contains(fix, w) {
			t.Fatalf("fix %q lacks %q", fix, w)
		}
	}
	if strings.Contains(fix, "magnum-signing.pem") {
		t.Fatalf("fix %q leaves a file in the current folder", fix)
	}
}

// An ad-hoc signed bin/magnum (a build without the keychain's
// SIGN_IDENTITY) with the slots on an external volume warns: each rebuild
// is a new program to macOS, which asks again for access to the volume,
// and the daemons block until you allow it. The fix makes the identity.
func TestDoctorWarnsThatAnAdhocBuildIsAskedAgainForTheVolume(t *testing.T) {
	d, asked := signatureDoctor(t, "/Volumes/Work/shop.review{n}", "/Users/alice/shop.factory{n}", codesignAdhoc, 0, identitiesValid)
	cs := doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorWarn {
		t.Fatalf("checks %+v, want one WARN", cs)
	}
	want := "each rebuild makes macOS ask again for access to /Volumes/Work; the daemons block until you allow it"
	if !strings.Contains(cs[0].Detail, want) || !strings.Contains(cs[0].Detail, "ad-hoc") {
		t.Fatalf("detail %q, want %q and the ad-hoc signature", cs[0].Detail, want)
	}
	for _, w := range []string{"magnum local signing", "Certificate Assistant", "security import", "make build"} {
		if !strings.Contains(cs[0].Fix, w) {
			t.Fatalf("fix %q lacks %q: it must say how to make or import the identity", cs[0].Fix, w)
		}
	}
	// A certificate made or imported so is not trusted for code signing
	// (the 2026-12-04 cause): the fix trusts it too, or the next rebuild
	// is asked again.
	trustFix(t, cs[0].Fix, "magnum local signing")
	if len(*asked) != 1 || !slices.Contains((*asked)[0], "/Volumes/Work/shop.review1") || !slices.Contains((*asked)[0], "/Users/alice/shop.factory1") {
		t.Fatalf("volumes asked for %v, want the slots and the copies", *asked)
	}
	onlyReads(t, d)

	// The factory's copies alone on the volume warn the same.
	d, _ = signatureDoctor(t, "/Users/alice/shop.review{n}", "/Volumes/Work/shop.factory{n}", codesignAdhoc, 0, identitiesValid)
	if cs := doctorSignature(context.Background(), d); len(cs) != 1 || cs[0].Status != doctorWarn {
		t.Fatalf("copies on the volume: %+v, want a WARN", cs)
	}
}

// A binary signed with an identity the keychain holds as a valid
// code-signing identity keeps macOS's grant across rebuilds: nothing to
// warn of.
func TestDoctorPassesABuildSignedWithAValidIdentity(t *testing.T) {
	d, _ := signatureDoctor(t, "/Volumes/Work/shop.review{n}", "/Volumes/Work/shop.factory{n}", codesignIdentity, 0, identitiesValid)
	cs := doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorPass || !strings.Contains(cs[0].Detail, "magnum local signing") {
		t.Fatalf("checks %+v, want one PASS naming the identity", cs)
	}
	onlyReads(t, d)
}

// 2026-12-04: bin/magnum was signed with the keychain's "magnum local
// signing", but its certificate was not trusted for code signing
// (CSSMERR_TP_NOT_TRUSTED), so the signature kept no grant and macOS asked
// again after the rebuild. Doctor warns and names the trust command; it
// trusts nothing itself.
func TestDoctorWarnsThatABuildSignedWithAnUntrustedIdentityIsAskedAgain(t *testing.T) {
	d, _ := signatureDoctor(t, "/Volumes/Work/shop.review{n}", "", codesignIdentity, 0, identitiesUntrusted)
	cs := doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorWarn {
		t.Fatalf("checks %+v, want one WARN", cs)
	}
	for _, w := range []string{`"magnum local signing"`, "not a valid code-signing identity", "CSSMERR_TP_NOT_TRUSTED",
		"each rebuild makes macOS ask again for access to /Volumes/Work"} {
		if !strings.Contains(cs[0].Detail, w) {
			t.Fatalf("detail %q lacks %q", cs[0].Detail, w)
		}
	}
	trustFix(t, cs[0].Fix, "magnum local signing")
	if strings.Contains(cs[0].Fix, "Certificate Assistant") {
		t.Fatalf("fix %q makes a new identity for one the keychain holds", cs[0].Fix)
	}
	// Trusting the leaf fits a self-signed certificate, the identity the
	// README makes; one a certificate authority issued needs its chain.
	for _, w := range []string{"self-signed certificate", "certificate authority"} {
		if !strings.Contains(cs[0].Fix, w) {
			t.Fatalf("fix %q lacks %q: it must say which certificate it fits", cs[0].Fix, w)
		}
	}
	onlyReads(t, d)

	// An identity the keychain does not hold at all is made or imported.
	d, _ = signatureDoctor(t, "/Volumes/Work/shop.review{n}", "", codesignIdentity, 0, identitiesNone)
	cs = doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorWarn || !strings.Contains(cs[0].Detail, "not a valid code-signing identity") ||
		!strings.Contains(cs[0].Fix, "Certificate Assistant") {
		t.Fatalf("identity not in the keychain: %+v, want a WARN whose fix makes it", cs)
	}
	onlyReads(t, d)
}

// With every slot and copy on the boot volume no grant is asked for, and
// neither codesign nor security is even run.
func TestDoctorPassesTheSignatureWhenNothingIsOnAnotherVolume(t *testing.T) {
	d, _ := signatureDoctor(t, "/Users/alice/shop.review{n}", "/Users/alice/shop.factory{n}", codesignAdhoc, 0, identitiesUntrusted)
	cs := doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorPass {
		t.Fatalf("checks %+v, want one PASS", cs)
	}
	if calls := d.Run.(*execx.Fake).Calls; len(calls) != 0 {
		t.Fatalf("ran %d commands for no volume", len(calls))
	}
}

// An unsigned binary keeps no grant either; one codesign cannot read, or a
// keychain security cannot list, is a SKIP that says why.
func TestDoctorReadsAnUnsignedOrUnreadableBinary(t *testing.T) {
	d, _ := signatureDoctor(t, "/Volumes/Work/shop.review{n}", "", "/x/bin/magnum: code object is not signed at all\n", 1, identitiesValid)
	if cs := doctorSignature(context.Background(), d); len(cs) != 1 || cs[0].Status != doctorWarn {
		t.Fatalf("unsigned: %+v, want a WARN", cs)
	}
	d, _ = signatureDoctor(t, "/Volumes/Work/shop.review{n}", "", "/x/bin/magnum: No such file or directory\n", 1, identitiesValid)
	cs := doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorSkip || !strings.Contains(cs[0].Detail, "No such file or directory") {
		t.Fatalf("unreadable: %+v, want a SKIP naming why", cs)
	}
	d, _ = signatureDoctor(t, "/Volumes/Work/shop.review{n}", "", codesignIdentity, 0, identitiesValid)
	d.Run.(*execx.Fake).Rules[1].Result = execx.Result{Code: 1, Stderr: []byte("security: SecKeychainSearchCopyNext: The specified keychain could not be found.\n")}
	cs = doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorSkip || !strings.Contains(cs[0].Detail, "keychain could not be found") {
		t.Fatalf("keychain unreadable: %+v, want a SKIP naming why", cs)
	}
}

// Off macOS the signature check is a SKIP that runs nothing: code signatures
// and the access grant a rebuild loses are macOS's, and the server has no
// codesign or security (L2's leftover), however the volumes lie.
func TestDoctorSkipsTheSignatureOffMacOS(t *testing.T) {
	storetest.Serial(t) // sets the host's system
	t.Cleanup(execx.SetHostOS("linux"))
	d, asked := signatureDoctor(t, "/Volumes/Work/shop.review{n}", "/Volumes/Work/shop.factory{n}", codesignAdhoc, 0, identitiesNone)
	cs := doctorSignature(context.Background(), d)
	if len(cs) != 1 || cs[0].Status != doctorSkip || !strings.Contains(cs[0].Detail, "macOS") {
		t.Fatalf("checks %+v, want one SKIP naming macOS", cs)
	}
	if n := len(d.Run.(*execx.Fake).Calls); n != 0 || len(*asked) != 0 {
		t.Fatalf("ran %d commands and read the volumes %d times off macOS, want none", n, len(*asked))
	}
}
