package config

import "testing"

// Off macOS the daemons run as the server's system units, which the
// infrastructure names magnum-review.service and magnum-factory.service:
// the defaults, which a user config may rename.
func TestSystemdUnitsDefaultToTheServersUnitNames(t *testing.T) {
	cfg := Defaults()
	if cfg.Daemon.SystemdUnit != "magnum-review.service" || cfg.Factory.SystemdUnit != "magnum-factory.service" {
		t.Fatalf("units = %q and %q, want magnum-review.service and magnum-factory.service",
			cfg.Daemon.SystemdUnit, cfg.Factory.SystemdUnit)
	}
	got, err := loadFiles(t, t.TempDir(), map[string]string{
		"config.toml": minimalConfig,
		"user.toml":   "[daemon]\nsystemd_unit = \"magnum@review.service\"\n[factory]\nsystemd_unit = \"magnum@factory.service\"\n",
	})
	if err != nil {
		t.Fatal(err)
	}
	if got.Daemon.SystemdUnit != "magnum@review.service" || got.Factory.SystemdUnit != "magnum@factory.service" {
		t.Fatalf("units = %q and %q after the user config", got.Daemon.SystemdUnit, got.Factory.SystemdUnit)
	}
}

// A unit name goes on systemctl's command line: one that is no service
// unit's name (a path, a space, a leading dash, another kind of unit) is
// refused at the load, naming the key.
func TestSystemdUnitMustBeAServiceUnitsName(t *testing.T) {
	for _, tc := range []struct{ section, line, want string }{
		{"daemon", `systemd_unit = "-p.service"`, "daemon.systemd_unit"},
		{"daemon", `systemd_unit = "magnum review.service"`, "daemon.systemd_unit"},
		{"factory", `systemd_unit = "magnum-factory.socket"`, "factory.systemd_unit"},
		{"factory", `systemd_unit = ""`, "factory.systemd_unit"},
	} {
		t.Run(tc.want+" "+tc.line, func(t *testing.T) {
			_, err := loadFiles(t, t.TempDir(), map[string]string{
				"config.toml": minimalConfig,
				"user.toml":   "[" + tc.section + "]\n" + tc.line + "\n",
			})
			wantError(t, err, tc.want)
		})
	}
}
