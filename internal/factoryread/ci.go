package factoryread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/zhuravel/magnum/internal/fixwork"
)

// CIRecords are the factory's own CI records of one of your PRs, as magnum
// reads them from the factory's PR work row (pr_work, registry.PRWork) for
// its poll (DECISIONS "The poll reads the checks of a PR whose factory start
// waits"): its start of the PR's CI workflow at a head (Start: the look's or
// the one after its push, pr_work.ci_dispatch_json) and its read of the
// head's runs with its re-run of the one that started no job (Rerun:
// ci_rerun_json), in fixwork's types; zero for none.
type CIRecords struct {
	Start fixwork.CIStart
	Rerun fixwork.CIRerun
}

// CIOf reads the CI records of PR number of repo ("owner/name", any case)
// in the factory's registry at path, read only and in one snapshot. A PR
// the factory has no row of, a registry without the PR work table (a
// factory older than it) and a registry that does not exist give the zero
// records and no error. A registry that cannot be read, and a record that
// does not parse, are an error, which the caller decides about.
func CIOf(ctx context.Context, path, repo string, number int) (CIRecords, error) {
	db, ok, err := openPRWork(ctx, path)
	if err != nil || !ok {
		return CIRecords{}, err
	}
	defer db.Close()
	var start, rerun string
	err = db.QueryRowContext(ctx, `SELECT ci_dispatch_json, ci_rerun_json FROM pr_work WHERE repo = ? COLLATE NOCASE AND number = ?`, repo, number).
		Scan(&start, &rerun)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return CIRecords{}, nil
	case err != nil:
		return CIRecords{}, fmt.Errorf("read the factory's CI records of %s#%d: %w", repo, number, err)
	}
	var out CIRecords
	if err := json.Unmarshal([]byte(start), &out.Start); err != nil {
		return CIRecords{}, fmt.Errorf("read the factory's start of the CI of %s#%d: %w", repo, number, err)
	}
	if err := json.Unmarshal([]byte(rerun), &out.Rerun); err != nil {
		return CIRecords{}, fmt.Errorf("read the factory's re-run of the CI of %s#%d: %w", repo, number, err)
	}
	return out, nil
}
