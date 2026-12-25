---
name: magnum-session
description: For a chat session a person talks to, on a pull request of a repository magnum watches. After a fix or a push the person approved, reply in each review thread the commit answers, right after the push, without asking again, and do the other routine steps too (a review request, the CI run, the PR description). Use when you fix review findings, push to a pull request, answer review threads or ask for a review. Never for an agent magnum started (MAGNUM_PR_URL, MAGNUM_REPORT_DIR, MAGNUM_STAGING_RESOLVE, MAGNUM_FACTORY_TASK or MAGNUM_FACTORY_CALL is in its environment), which follows its own prompt alone.
---
<!-- managed by magnum: session skill v1; `magnum hooks install` writes this file and overwrites it on an upgrade -->

# Magnum session

If magnum started you, stop here and follow your own prompt. This lists the names of the variables that say so (never print their values); no output means a person started you:

```sh
awk 'BEGIN{for(k in ENVIRON)print k}' | grep -xE 'MAGNUM_PR_URL|MAGNUM_REPORT_DIR|MAGNUM_STAGING_RESOLVE|MAGNUM_FACTORY_TASK|MAGNUM_FACTORY_CALL'
```

## What a yes covers

A yes to a fix or a push also covers its routine steps. Do them without a question:

- a short factual reply in each review thread the commit answers: "Fixed in <sha7>." plus what changed
- a new review request, if one is still needed
- the full CI run
- the PR description, when the change makes it wrong

Post the replies right after the push. Never push a fix of a finding and leave its thread silent.

Ask first only when you disagree with a finding, promise something, or a real choice is open.

## How to post

Use `magnum comment <owner/repo#N>`, with the text on standard input. It posts as magnum's GitHub App, not as the person.

- `--reply-to <id>` replies in a review thread (the number id of any comment in it)
- `--request-review <login>` asks for a review
- `--title "<text>"` changes the title
- without a flag, it comments on the conversation

Run it with `--dry-run` first, then the same line without it:

```sh
magnum comment owner/repo#12 --reply-to 345 --dry-run <<'TEXT'
Fixed in abc1234. The export now skips deleted rows.
TEXT
```

If it refuses because magnum does not watch the repository, post the same text with plain `gh`. If it refuses for another reason, tell the person what it said. After an unclear failure (exit 1), run the same line again: it posts no second copy.
