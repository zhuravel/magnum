package factoryread

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"

	"github.com/zhuravel/magnum/internal/fixwork"
	"github.com/zhuravel/magnum/internal/paths"
)

// CIRecords are the factory's own CI records of one of your PRs, as magnum
// reads them from the factory's PR work row (pr_work, registry.PRWork) for
// its poll (DECISIONS "The poll reads the checks of a PR whose factory start
// waits"): its start of the PR's CI workflow at a head (Start: the look's or
// the one after its push, pr_work.ci_dispatch_json) and its read of the
// head's runs with its re-run of the one that started no job (Rerun:
// ci_rerun_json), in fixwork's types; zero for none. Push is the factory's
// last push to the PR whose CI start it has not decided yet (the PR work's
// pushed.json, which CIIn alone reads: magnum's own staging deploy waits
// for the start the push owes); zero for none.
type CIRecords struct {
	Start fixwork.CIStart
	Rerun fixwork.CIRerun
	Push  fixwork.CIPush
}

// CIPushedFile is the factory's record of its last push in a PR work's
// folder (the factory's fix_ci_push.go), kept until its CI start decided
// on the push.
const CIPushedFile = "pushed.json"

// CIOf reads the CI records of PR number of repo ("owner/name", any case)
// in the factory's registry at path, read only and in one snapshot. A PR
// the factory has no row of, a registry without the PR work table (a
// factory older than it) and a registry that does not exist give the zero
// records and no error. A registry that cannot be read, and a record that
// does not parse, are an error, which the caller decides about.
func CIOf(ctx context.Context, path, repo string, number int) (CIRecords, error) {
	out, _, err := ciOf(ctx, path, repo, number)
	return out, err
}

// CIIn is CIOf of the factory's registry of layout l, with the push whose
// CI start the factory has not decided yet (Push: pushed.json in the PR
// work's folder, named as its row names the repository). No such record is
// no push; one that cannot be read or does not parse is an error.
func CIIn(ctx context.Context, l paths.Layout, repo string, number int) (CIRecords, error) {
	out, row, err := ciOf(ctx, l.FactoryDB(), repo, number)
	if err != nil || row == "" {
		return out, err
	}
	root, err := os.OpenRoot(l.FactoryPRWork(row, number))
	if errors.Is(err, fs.ErrNotExist) {
		return out, nil
	} else if err != nil {
		return CIRecords{}, fmt.Errorf("read the factory's push to %s#%d: %w", repo, number, err)
	}
	defer root.Close()
	b, err := readWithin(root, CIPushedFile)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return out, nil
	case err != nil:
		return CIRecords{}, fmt.Errorf("read the factory's push to %s#%d: %w", repo, number, err)
	}
	if err := json.Unmarshal(b, &out.Push); err != nil {
		return CIRecords{}, fmt.Errorf("read the factory's push to %s#%d: %w", repo, number, err)
	}
	return out, nil
}

// ciOf is CIOf, with the repository as the PR work row names it (row: the
// folder of its records is named for it; "" for no row).
func ciOf(ctx context.Context, path, repo string, number int) (CIRecords, string, error) {
	db, ok, err := openPRWork(ctx, path)
	if err != nil || !ok {
		return CIRecords{}, "", err
	}
	defer db.Close()
	var row, start, rerun string
	err = db.QueryRowContext(ctx, `SELECT repo, ci_dispatch_json, ci_rerun_json FROM pr_work WHERE repo = ? COLLATE NOCASE AND number = ?`, repo,
		number).Scan(&row, &start, &rerun)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return CIRecords{}, "", nil
	case err != nil:
		return CIRecords{}, "", fmt.Errorf("read the factory's CI records of %s#%d: %w", repo, number, err)
	}
	var out CIRecords
	if err := json.Unmarshal([]byte(start), &out.Start); err != nil {
		return CIRecords{}, "", fmt.Errorf("read the factory's start of the CI of %s#%d: %w", repo, number, err)
	}
	if err := json.Unmarshal([]byte(rerun), &out.Rerun); err != nil {
		return CIRecords{}, "", fmt.Errorf("read the factory's re-run of the CI of %s#%d: %w", repo, number, err)
	}
	return out, row, nil
}
