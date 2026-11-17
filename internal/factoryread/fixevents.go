package factoryread

// The factory's events of one PR's fix work, as `magnum fix --wait` follows
// the factory's loop of a PR it fixes (DECISIONS "`magnum fix --wait` and
// `magnum open` on a PR the factory fixes"): the factory writes them to its
// audit log (the registry's events table) with the work's key in front of
// their words ("owner/name#N: …", its workKey), its loop's ends among them
// (fix.done, fix.needs_you, fix.capped, fix.failed, fix.ended, fix.stopped)
// and what a queued fix waits for (fix.waits). A follower reads the newest
// event's id once, before its request goes out (LastEvent), and then each
// poll the work's events after the last one it read (FixEventsAfter): one
// read-only open of the registry and one query over the ids after the
// cursor, never the whole table.

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/scrub"
	"github.com/zhuravel/magnum/internal/store"
)

// FixEvent is one event of a PR's fix work in the factory's audit log: its
// id (a follower's cursor), when the factory wrote it, its kind and its
// words after the work's key (Text: "the fix loop ends clean after 2 fix
// cycles: …").
type FixEvent struct {
	ID   int64
	At   time.Time
	Kind string
	Text string
}

// FixEventsMax bounds the events one FixEventsAfter returns: a follower
// that reads them each poll reads the rest at the next.
const FixEventsMax = 200

// LastEvent is the id of the newest event in the factory's registry of
// layout l (read only, never created, never migrated): the cursor a
// follower reads before its request goes out, so that what the request
// starts comes after it. 0 when the registry does not exist, has no fix
// work (a factory older than it) or holds no event.
func LastEvent(ctx context.Context, l paths.Layout) (int64, error) {
	db, ok, err := openPRWork(ctx, l.FactoryDB())
	if err != nil || !ok {
		return 0, err
	}
	defer db.Close()
	var id sql.NullInt64
	if err := db.QueryRowContext(ctx, "SELECT max(id) FROM events").Scan(&id); err != nil {
		return 0, fmt.Errorf("read the factory's events: %w", err)
	}
	return id.Int64, nil
}

// The reads of a work's events: by its key alone, or by its key and the key
// as the factory's scrub stores it.
const (
	fixEventsByKey  = "SELECT id, at, kind, text FROM events WHERE id > ? AND substr(text, 1, ?) = ? ORDER BY id LIMIT ?"
	fixEventsByKeys = "SELECT id, at, kind, text FROM events WHERE id > ? AND (substr(text, 1, ?) = ? OR substr(text, 1, ?) = ?) " +
		"ORDER BY id LIMIT ?"
)

// FixEventsAfter reads the events of the fix work of PR pr (its repository
// as the factory stores it, FixLoop.PR) written after event after (an id),
// oldest first, at most FixEventsMax: the ones whose words start with the
// work's key ("<repo>#<n>: ") or with that key as the factory stores it
// (fixEventKeys), the key cut off. The registry of layout l is opened read
// only, never created and never migrated, and read with one query of bound
// parameters over the ids after the cursor; none when it does not exist or
// has no fix work.
func FixEventsAfter(ctx context.Context, l paths.Layout, pr PR, after int64) ([]FixEvent, error) {
	db, ok, err := openPRWork(ctx, l.FactoryDB())
	if err != nil || !ok {
		return nil, err
	}
	defer db.Close()
	keys := fixEventKeys(pr)
	query, args := fixEventsByKey, []any{after}
	if len(keys) > 1 {
		query = fixEventsByKeys
	}
	for _, key := range keys {
		args = append(args, utf8.RuneCountInString(key), key)
	}
	rows, err := db.QueryContext(ctx, query, append(args, FixEventsMax)...)
	if err != nil {
		return nil, fmt.Errorf("read the factory's events of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	defer rows.Close()
	var out []FixEvent
	for rows.Next() {
		var ev FixEvent
		var at string
		if err := rows.Scan(&ev.ID, &at, &ev.Kind, &ev.Text); err != nil {
			return nil, fmt.Errorf("read the factory's events of %s#%d: %w", pr.Repo, pr.Number, err)
		}
		ev.At, _ = store.ParseTime(at)
		for _, key := range keys {
			if rest, cut := strings.CutPrefix(ev.Text, key); cut {
				ev.Text = rest
				break
			}
		}
		out = append(out, ev)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the factory's events of %s#%d: %w", pr.Repo, pr.Number, err)
	}
	return out, nil
}

// fixEventKeys are the keys the words of the factory's events of PR pr's fix
// work start with: its work key ("<repo>#<n>: "), then, when the factory's
// scrub rewrites it, the key as the factory stores it. The factory writes
// every event's words through scrub.Text, whose host pass rewrites a dotted
// name under a top-level domain, so a repository named like a host
// (example/shop.io) has its events stored under "example/<host>#5: "; the
// stored key is scrub.Text of the key alone, never a copy of its rule. Two
// repositories whose keys scrub alike (example/shop.io#5 and
// example/shop.com#5) share that key, and a follower of either reads both
// works' events (DECISIONS: a known collision).
func fixEventKeys(pr PR) []string {
	key := pr.Repo + "#" + strconv.Itoa(pr.Number) + ": "
	if stored := scrub.Text(key); stored != key {
		return []string{key, stored}
	}
	return []string{key}
}
