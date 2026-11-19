package cli

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/zhuravel/magnum/internal/scratch"
	"github.com/zhuravel/magnum/internal/slots"
	"github.com/zhuravel/magnum/internal/tui"
)

// doctorScratchShown is how many checkouts a scratch row names.
const doctorScratchShown = 3

// doctorScratchCheckout is one configured checkout as the scratch check
// reads it: the daemon's space it is in, where its volume's top is and
// whether that is the home folder's disk.
type doctorScratchCheckout struct {
	path, top string
	space     *scratch.Space
	home      bool
}

// doctorScratch checks where the agents' scratch goes (internal/scratch):
// a WARN when a configured checkout of a review slot (a pool slot, a
// watch's clone_root) or of a factory copy, and so its agents' scratch
// root, is on the home folder's disk while another is on another volume
// (the scratch of those agents lands on the internal disk); a WARN when
// the longest scratch folder of those checkouts is longer than
// scratch.MaxPath (a tool's Unix socket under TMPDIR would not fit); and,
// read with du, the size of every scratch root that is there and of the
// reports folder.
func doctorScratch(ctx context.Context, d doctorDeps) []doctorCheck {
	if d.Config == nil || d.UserHome == "" {
		return nil
	}
	review, factory := scratch.New(scratch.Review, d.UserHome), scratch.New(scratch.Factory, d.UserHome)
	if d.Device != nil {
		review, factory = review.WithDevice(d.Device), factory.WithDevice(d.Device)
	}
	copies := slices.DeleteFunc(slots.FactoryCheckouts(d.Config, d.Layout), func(p string) bool { return p == d.Layout.FactoryCheckouts() })
	var cs []doctorScratchCheckout
	var out []doctorCheck
	for _, set := range []struct {
		space *scratch.Space
		paths []string
	}{{review, slots.ReviewCheckouts(d.Config)}, {factory, copies}} {
		for _, p := range set.paths {
			top, home, err := set.space.VolumeTop(p)
			if err != nil {
				out = append(out, doctorWarned("scratch root", "no scratch root for "+inspTilde(p)+": "+err.Error(),
					"put the checkout under the home folder or on a mounted volume"))
				continue
			}
			cs = append(cs, doctorScratchCheckout{path: p, top: top, space: set.space, home: home})
		}
	}
	out = append(out, doctorScratchDisk(cs)...)
	out = append(out, doctorScratchLength(d, cs)...)
	return append(out, doctorScratchSizes(ctx, d, cs)...)
}

// doctorScratchDisk is the row of the scratch roots' disks.
func doctorScratchDisk(cs []doctorScratchCheckout) []doctorCheck {
	const name = "scratch disk"
	var home, other []string
	var roots []string
	for _, c := range cs {
		if root, err := c.space.Root(c.path); err == nil && !slices.Contains(roots, inspTilde(root)) {
			roots = append(roots, inspTilde(root))
		}
		if c.home {
			home = append(home, inspTilde(c.path))
		} else if !slices.Contains(other, c.top) {
			other = append(other, c.top)
		}
	}
	switch {
	case len(cs) == 0:
		return nil
	case len(home) > 0 && len(other) > 0:
		shown := home[:min(len(home), doctorScratchShown)]
		more := ""
		if n := len(home) - len(shown); n > 0 {
			more = fmt.Sprintf(" and %d more", n)
		}
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("%s%s %s on the home folder's disk while other checkouts are on %s: "+
			"their agents' scratch goes to the home folder's disk (~/.ms)", strings.Join(shown, ", "), more,
			pluralVerb(len(home)), strings.Join(other, ", ")),
			"move them to the work volume: a [[pool]]'s slot_path, a [[watch]]'s clone_root, a [[factory.repo]]'s copies")}
	}
	return []doctorCheck{doctorOK(name, "the agents' scratch goes to "+strings.Join(roots, ", "))}
}

// pluralVerb is "is" for one, "are" for more.
func pluralVerb(n int) string {
	if n == 1 {
		return "is"
	}
	return "are"
}

// doctorScratchLength is the row of the longest scratch folder.
func doctorScratchLength(d doctorDeps, cs []doctorScratchCheckout) []doctorCheck {
	const name = "scratch path"
	var roles []string
	for _, r := range slices.Concat(d.Config.Roles, d.Config.Factory.Roles) {
		roles = append(roles, r.Name)
	}
	longest := ""
	for _, c := range cs {
		for _, r := range roles {
			if dir, err := c.space.Dir(c.path, r); err == nil && len(dir) > len(longest) {
				longest = dir
			}
		}
	}
	switch {
	case longest == "":
		return nil
	case len(longest) > scratch.MaxPath:
		return []doctorCheck{doctorWarned(name, fmt.Sprintf("the longest scratch folder, %s, is %d characters, more than macOS's own TMPDIR (%d): "+
			"a tool's Unix socket under it (Spring, DRb) may not fit in 104 bytes", longest, len(longest), scratch.MaxPath),
			"put the checkouts on a volume with a shorter name")}
	}
	return []doctorCheck{doctorOK(name, fmt.Sprintf("the longest scratch folder is %d characters (at most %d)", len(longest), scratch.MaxPath))}
}

// doctorScratchSizes is the row of the scratch roots' and the reports
// folder's sizes, each read with du (a folder that is not there is left
// out).
func doctorScratchSizes(ctx context.Context, d doctorDeps, cs []doctorScratchCheckout) []doctorCheck {
	const name = "scratch size"
	var dirs []string
	for _, c := range cs {
		if root, err := c.space.Root(c.path); err == nil && !slices.Contains(dirs, root) {
			dirs = append(dirs, root)
		}
	}
	for _, sp := range []*scratch.Space{scratch.New(scratch.Review, d.UserHome), scratch.New(scratch.Factory, d.UserHome)} {
		if root := filepath.Join(d.UserHome, scratch.Top, sp.Name()); !slices.Contains(dirs, root) {
			dirs = append(dirs, root) // the home folder's roots, where a checkout on the home disk (the fix checkouts) puts its scratch
		}
	}
	dirs = append(dirs, d.Layout.Reviews())
	var parts []string
	for _, dir := range dirs {
		if _, err := os.Stat(dir); err != nil {
			continue
		}
		bytes, err := doctorDu(ctx, d, dir)
		if err != nil {
			return []doctorCheck{doctorWarned(name, "could not size "+inspTilde(dir)+": "+err.Error(), "")}
		}
		label := inspTilde(dir)
		if dir == d.Layout.Reviews() {
			label = "the reports folder " + label
		}
		parts = append(parts, label+" "+tui.HumanBytes(bytes))
	}
	if len(parts) == 0 {
		return nil
	}
	return []doctorCheck{doctorOK(name, strings.Join(parts, ", "))}
}

// doctorDu is the bytes du counts under dir.
func doctorDu(ctx context.Context, d doctorDeps, dir string) (int64, error) {
	out, err := doctorExec(ctx, d, time.Minute, "", nil, "du", "-sk", dir)
	if err != nil {
		return 0, err
	}
	f := strings.Fields(out)
	if len(f) == 0 {
		return 0, fmt.Errorf("du printed nothing")
	}
	kb, err := strconv.ParseInt(f[0], 10, 64)
	if err != nil {
		return 0, err
	}
	return kb * 1024, nil
}
