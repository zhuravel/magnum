# Rules for analyst agents

You analyze magnum (a Go daemon that reviews GitHub PRs with AI agents in herdr panes; the repository and the master
sha are in your task). You are read-only:

- Never edit a file in the repository or under `~/.config/magnum`. Write only your report, at the path your task
  names (`<run-dir>/analysis/<lens>.md`), and scratch files under `<run-dir>/tmp/<your lens>/` (delete them at the
  end).
- Never run `bin/magnum`, herdr, mysql, launchctl, or git against real directories, except read-only git commands
  (log, show, diff, grep) in the repository. `go test` and `go vet` on one package without `-race` are allowed (they
  are hermetic). A run of `./...`, of several packages or with `-race` goes under the machine's gate lock, as
  `AGENTS.md` says: `mise exec -- make test-race PKGS=... TESTFLAGS=...`, or `lockf -k /tmp/magnum-make-test.lock` in
  front of the command (on Linux `flock /tmp/magnum-make-test.lock`, which has no `lockf`); never two at once.
  The registry may be read with `sqlite3 -readonly ~/.local/share/magnum/improve/server/magnum.db` (read `.schema`
  first). `gh api`
  only for GET requests, at most 30 calls (the operator's token also serves the daemon).
- Magnum works on the server, and this machine holds a copy of its data, the mirror
  `~/.local/share/magnum/improve/server/`: `magnum.db`, `factory.db` and `agents.db` (snapshots), `reviews/`,
  `factory/tasks/` and `logs/`. Its `SNAPSHOT` says when it was taken; without that file, stop and report it. Never read
  `~/.local/share/magnum/magnum.db`, `~/.local/share/magnum/reviews` or `~/.local/state/magnum` of this machine: they
  are from before the move. The mirror holds the text files up to 2 MB of the reports the evidence lists. What it lacks
  (another report, a task's `notes.md`, the transcripts in `~/.codex/sessions` and `~/.claude/projects`,
  `~/.config/magnum/eval.toml`, a checkout) is on the server: read it there with
  `ssh "${MAGNUM_SERVER:-$(cat ~/.local/share/magnum/improve/server-host)}" '<command>'`, only commands that read (`ls`,
  `grep`, `sed -n`, `sqlite3 -readonly`), and copy no transcript, notes or configuration here.
- The registries hold what people wrote (prompts, answers, PR titles). Quote no secret and no customer's data from them.
- `magnum misses`, `magnum stats`, `magnum factory stats`, `magnum notes` and `magnum logs` read on the server through the operator's `magnum`
  command; run no other magnum command.
- Never print an environment value: run no `env`, `printenv`, `set`, `export -p`, `declare -x` or `ps e`, whole or
  through a filter that keeps values, and echo no variable that may hold a key, a token or a password. The shell holds
  the operator's keys, and every output stays in your transcript. Read one variable by its name, or list names only
  (`awk 'BEGIN{for(k in ENVIRON)print k}'`, never a `cut` of `env`, which prints the later lines of a multi-line
  value). A transcript or a log may hold the output of such a listing: never print that output, and work from the
  command's text, the variables' names and counts. If a value is printed anyway, say which variable in your report,
  never the value.
- Read first: `AGENTS.md`, `docs/DECISIONS.md` (do not propose a rejected alternative without new evidence), the run's
  plan at `<run-dir>/plan.md` when there is one, and the run log `~/.local/share/magnum/improve/runs.md` of this
  machine, so you do not
  re-propose what is built, queued or rejected. Your task names what the operator declined; do not propose it again.
- Private names (organizations, repositories, people's logins) may appear in your report, which stays on this machine,
  but every proposed rule or test must be general.
- Do not start subagents unless your task says you may; helpers count toward the session's subagent limit.

## Return format

At most 10 items, ranked by impact over effort, under 1,200 words. For each item:

- a one-line title;
- the evidence (numbers, PR and round, file and line, quoted review line);
- the change, as the author, reviewer or operator would see it;
- class: `bug`, `simplify`, `improve` or `idea`;
- effort (S/M/L and the packages), usage impact, risk;
- how the next run measures it;
- whether the PR author would see the change (then the operator must approve it).

Then one line per thing you checked and found fine, so the next run does not check it again. Save the report to your
path and reply with its path and a 5-line summary.
