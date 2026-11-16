package fixwork

// The owner of a PR's fixes (DECISIONS "The fix loop moves into the
// factory", the interlock): magnum's registry holds one row per PR that
// magnum does not fix itself, KVPRFixOwner, and magnum is the arbiter of
// it. No row means magnum fixes the PR. A row says OwnerFactory, the
// factory fixes it, or OwnerReturning, the PR goes back to magnum and
// neither daemon starts a fixer on it until magnum takes the row away.
// Magnum writes the row by compare-and-set, only at a quiet point, and
// reads it locally; the factory reads it across processes with this type,
// read only. A row that does not read is a failed read: either daemon
// refuses a fixer start on it, so no PR gets two fixers.

import (
	"encoding/json"
	"fmt"
	"time"
)

// KVPRFixOwner holds who fixes the PR prID when it is not magnum
// (FixOwner as JSON); no row: magnum.
func KVPRFixOwner(prID int64) string { return fmt.Sprintf("pr.%d.fix_owner", prID) }

// Owners of a PR's fixes (FixOwner.Owner).
const (
	// OwnerFactory: the factory fixes the PR, and magnum starts no fixer
	// on it.
	OwnerFactory = "factory"
	// OwnerReturning: the PR goes back to magnum, which takes the row away
	// once the factory's lease shows no work of the factory's since its
	// import; meanwhile neither daemon starts a fixer on it.
	OwnerReturning = "returning"
)

// FixOwner is a PR's KVPRFixOwner row: Owner, since At (when magnum
// flipped the row to Owner: the factory keys its one import of the PR's
// records by the At of the flip to OwnerFactory), and By, what flipped it
// ("magnum fix --handover", "magnum fix --handover all"). Flipped is, for
// OwnerReturning, the At of the flip to the factory it returns from: a PR
// the factory worked before it saw the return stays the factory's under
// that flip again, so the factory imports it no second time.
type FixOwner struct {
	Owner   string    `json:"owner"`
	At      time.Time `json:"at"`
	By      string    `json:"by,omitempty"`
	Flipped time.Time `json:"flipped,omitzero"`
}

// Factory reports whether the factory fixes the PR (OwnerFactory): the only
// owner a factory's fixer may start on.
func (o FixOwner) Factory() bool { return o.Owner == OwnerFactory }

// Since is when the factory's fix records of the PR begin: its flip to the
// factory (At; for OwnerReturning, Flipped, the flip it returns from, else
// At). The readers of the fix records split at it (DECISIONS "The factory's
// held fixes start, and the fix data's readers split at the flip"): a PR
// with an owner row reads magnum's records from before Since and the
// factory's from it on, and a PR with none reads magnum's whole.
func (o FixOwner) Since() time.Time {
	if o.Owner == OwnerReturning && !o.Flipped.IsZero() {
		return o.Flipped
	}
	return o.At
}

// Value is the row as this build writes it.
func (o FixOwner) Value() (string, error) {
	if o.Owner != OwnerFactory && o.Owner != OwnerReturning {
		return "", fmt.Errorf("fix owner: no owner %q", o.Owner)
	}
	b, err := json.Marshal(o)
	if err != nil {
		return "", fmt.Errorf("fix owner: %w", err)
	}
	return string(b), nil
}

// ParseFixOwner reads a KVPRFixOwner row. A row that is no JSON, names an
// owner this build does not know or no time is an error: a reader that
// took it for no row would let magnum fix a PR the factory may fix.
func ParseFixOwner(raw string) (FixOwner, error) {
	var o FixOwner
	if err := json.Unmarshal([]byte(raw), &o); err != nil {
		return FixOwner{}, fmt.Errorf("fix owner %q: %w", clipRow(raw), err)
	}
	switch {
	case o.Owner != OwnerFactory && o.Owner != OwnerReturning:
		return FixOwner{}, fmt.Errorf("fix owner %q: no owner %q", clipRow(raw), o.Owner)
	case o.At.IsZero():
		return FixOwner{}, fmt.Errorf("fix owner %q: no time", clipRow(raw))
	}
	return o, nil
}

// KVPRFixOwnerGlob matches every KVPRFixOwner row, for one read of them
// all (FactoryFixed).
const KVPRFixOwnerGlob = "pr.*.fix_owner"

// FactoryFixes reports whether a reader of a PR's fix data (the board,
// `magnum status`, the factory screen: DECISIONS "The screens read the
// factory's fix loop of a PR it fixes") takes the PR as the factory's: its
// KVPRFixOwner row raw (found: the row exists) parses and names the
// factory. No row, a row of the way back (OwnerReturning) and a row that
// does not parse read as magnum's, as the factory screen's verdict reads
// them (ruling R3 of T7): a reader fails open and shows magnum's records,
// where an action refuses a row that does not parse.
func FactoryFixes(raw string, found bool) bool {
	if !found {
		return false
	}
	o, err := ParseFixOwner(raw)
	return err == nil && o.Factory()
}

// FactoryFixed are the PRs, by magnum's id, whose owner rows a reader takes
// as the factory's (FactoryFixes): vals are the rows by key, as one read of
// KVPRFixOwnerGlob gives them, so a screen's refresh reads them once,
// whatever the number of PRs; a key that is no KVPRFixOwner is no PR's.
func FactoryFixed(vals map[string]string) map[int64]bool {
	out := map[int64]bool{}
	for key, raw := range vals {
		var id int64
		if _, err := fmt.Sscanf(key, "pr.%d.fix_owner", &id); err != nil || KVPRFixOwner(id) != key {
			continue
		}
		if FactoryFixes(raw, true) {
			out[id] = true
		}
	}
	return out
}

// clipRow is at most 80 bytes of a row, for an error.
func clipRow(raw string) string {
	if len(raw) > 80 {
		return raw[:80] + "…"
	}
	return raw
}
