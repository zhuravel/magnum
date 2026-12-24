package pipeline

import (
	"cmp"
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/config"
	"github.com/zhuravel/magnum/internal/github"
	"github.com/zhuravel/magnum/internal/store"
	"github.com/zhuravel/magnum/internal/textx"
)

// Checks of a verified review that never change the round's outcome: a
// review posted twice under the run's marker, local paths in the posted
// text, failures of the review machine the judge kept out of the review;
// and the identity's footer, which magnum appends to it.

// ReviewDeleter is implemented by a GitHub client that can delete a
// pending (unsubmitted) review: DELETE /repos/{o}/{r}/pulls/{n}/reviews/{id}.
// GitHub refuses it for a submitted review. Optional: without it a
// duplicate draft is only reported.
type ReviewDeleter interface {
	DeletePendingReview(ctx context.Context, owner, repo string, number int, reviewID int64) error
}

// handleDuplicates reports reviews that carry the run's marker besides the
// kept one (round.duplicate_review) and deletes the pending ones. A
// submitted duplicate cannot be deleted through the API and stays, with a
// warning.
func (rd *round) handleDuplicates(ctx context.Context, p *postedReview) {
	if p == nil || len(p.duplicates)+len(p.pending) == 0 {
		return
	}
	var deleted, failed []int64
	del, canDelete := rd.r.GitHub.(ReviewDeleter)
	for _, id := range p.pending {
		if !canDelete {
			failed = append(failed, id)
			continue
		}
		if err := del.DeletePendingReview(ctx, rd.owner, rd.name, rd.in.PR.Number, id); err != nil {
			rd.logErr(ctx, err, "pipeline: delete pending review %d: %v", id, err)
			failed = append(failed, id)
			continue
		}
		deleted = append(deleted, id)
	}
	var msg []string
	if n := len(p.duplicates); n > 0 {
		msg = append(msg, fmt.Sprintf("%s (%s) carry the run's marker; kept %d, the first. GitHub cannot delete a submitted review: delete its comments or edit it by hand",
			textx.Count(n, "more submitted review", "more submitted reviews"), joinIDs(p.duplicates), p.id))
	}
	if len(deleted) > 0 {
		msg = append(msg, "deleted the pending duplicate "+joinIDs(deleted))
	}
	if len(failed) > 0 {
		msg = append(msg, "could not delete the pending duplicate "+joinIDs(failed))
	}
	text := strings.Join(msg, "; ")
	rd.mu.Lock()
	rd.res.Warnings = append(rd.res.Warnings, text)
	rd.mu.Unlock()
	rd.event(ctx, "warn", "round.duplicate_review", text, map[string]any{
		"kept": p.id, "duplicates": p.duplicates, "pending": p.pending, "deleted": deleted})
}

// footerMarker starts the footer magnum appends to a verified review
// (appendFooter): a later edit replaces everything from it on instead of
// adding a second footer, and AppendToReview puts its notes above it.
const footerMarker = "<!-- magnum:footer -->"

// oldJudgeFooter starts the footer judges wrote themselves before magnum
// appended one (the default review_footer until 2026-10-06): a review that
// carries it gets no second footer.
const oldJudgeFooter = "_Automated review by [Magnum](https://github.com/zhuravel/magnum)."

// simplifyAlias is the alias of the role that proposes simplifications
// (config.defaults.toml; `magnum review --simplify` means it too).
const simplifyAlias = "simplify"

// appendFooter renders the identity's footer template for the verified
// review p (res is the judge's result: whether the review is clean) and
// appends it, after a blank line and footerMarker, and writes the line on
// why the review brings no approval (approvalLine) under its verdict line
// (withApprovalLine), both in the one author-checked edit AppendToReview
// makes (round.footer, round.approval_line). It replaces a footer and a
// line magnum wrote before, so verifying a review again changes nothing.
// review_footer = "" appends no footer, and the line goes in all the same;
// a footer that does not render, or an edit GitHub refuses, is a warning.
func (rd *round) appendFooter(ctx context.Context, p *postedReview, res *judgeResult) {
	if p == nil || p.id == 0 || rd.in.DryRun {
		return
	}
	line, footer := rd.approvalLine(p, res), rd.footerText(ctx, p, res)
	if line == "" && footer == "" {
		return
	}
	var lined, footed bool
	changed, err := rd.r.editReview(ctx, rd.owner, rd.name, rd.in.PR.Number, p.id, func(body string) (string, bool) {
		body, lined = withApprovalLine(body, line)
		if footer != "" {
			body, footed = withFooter(body, footerMarker+"\n"+footer)
		}
		return body, lined || footed
	})
	if err != nil {
		rd.warn(ctx, "review %d: could not append %s: %v", p.id, editedWhat(line, footer), err)
		return
	}
	if changed && footed {
		rd.event(ctx, "info", "round.footer", fmt.Sprintf("review %d: appended the identity's footer", p.id), map[string]any{"review_id": p.id})
	}
	if changed && lined {
		rd.event(ctx, "info", "round.approval_line", fmt.Sprintf("review %d: wrote why it brings no approval under its verdict", p.id),
			map[string]any{"review_id": p.id})
	}
}

// footerText is the identity's footer of the verified review p, rendered
// (res is the judge's result); "" for review_footer = "", or a footer that
// does not render (a warning).
func (rd *round) footerText(ctx context.Context, p *postedReview, res *judgeResult) string {
	tmpl := rd.idCfg.Footer()
	if tmpl == "" {
		return ""
	}
	text, err := config.RenderFooter(tmpl, rd.footerData(p, res))
	if err != nil {
		rd.warn(ctx, "review %d: the footer does not render: %v", p.id, err)
		return ""
	}
	return text
}

// editedWhat names what appendFooter's edit of a review wrote, for its
// warning.
func editedWhat(line, footer string) string {
	switch {
	case line == "":
		return "the footer"
	case footer == "":
		return "why it brings no approval"
	}
	return "the footer and why it brings no approval"
}

// approvalMarker starts the line magnum writes under a verified review's
// verdict line on why it brings no approval (withApprovalLine): a later
// edit replaces the line after it instead of adding a second one.
const approvalMarker = "<!-- magnum:approval -->"

// approvalLine is the line the verified review p says under its verdict
// line on why it brings no approval (RoundInput.ApprovalLine, decided at
// dispatch), "" for none: the round has none, its review is no comment
// (an APPROVE, a changes request), the round is self-authored, or the
// judge's result (res) does not parse or leaves something to fix by the
// engine's rule.
func (rd *round) approvalLine(p *postedReview, res *judgeResult) string {
	decide := rd.in.ApprovalLine
	if decide == nil || res == nil || rd.selfAuthored() {
		return ""
	}
	event := normalizeEvent(p.state)
	if event == "" {
		event = normalizeEvent(res.Event)
	}
	var sum store.ReviewSummary
	if event != "COMMENTED" || !store.ParseReviewResult([]byte(res.Raw), &sum) {
		return ""
	}
	return decide(cmp.Or(p.commit, rd.in.TargetSHA), sum)
}

// nothingToFixStarts are the starts of the verdict lines of a review that
// leaves nothing to fix (the review skill's section 7): a clean one, a
// re-review's, one with optional findings alone.
var nothingToFixStarts = []string{"No problems found", "No new problems since", "No blocking problems."}

// withApprovalLine puts line, after approvalMarker on a line of its own,
// as its own paragraph in body: in place of the line after an earlier
// approvalMarker, else directly under the verdict line (verdictLineAt),
// else as the last paragraph above the footer (appendNote). false when
// line is "" or body carries it there already.
func withApprovalLine(body, line string) (string, bool) {
	if line == "" {
		return body, false
	}
	lines := strings.Split(body, "\n")
	if i := slices.IndexFunc(lines, func(l string) bool { return strings.TrimSpace(l) == approvalMarker }); i >= 0 {
		next := ""
		if i+1 < len(lines) {
			next = strings.TrimSpace(lines[i+1])
		}
		switch {
		case next == line:
			return body, false
		case next != "" && !strings.HasPrefix(next, "<!--"): // the earlier line; never the footer's marker
			lines[i+1] = line
		default:
			lines = slices.Insert(lines, i+1, line)
		}
		return strings.Join(lines, "\n"), true
	}
	v := verdictLineAt(lines)
	if v < 0 {
		return appendNote(body, approvalMarker+"\n"+line)
	}
	block := []string{"", approvalMarker, line}
	if v+1 < len(lines) && strings.TrimSpace(lines[v+1]) != "" {
		block = append(block, "")
	}
	return strings.Join(slices.Insert(lines, v+1, block...), "\n"), true
}

// verdictLineAt is the index in lines of a review body's verdict line when
// it is one of a review that leaves nothing to fix (nothingToFixStarts),
// read as the engine's reviewVerdictLine reads it: the first line that is
// not blank, past a bold lead alone on its line ("**Re-review a → b:**");
// -1 for any other.
func verdictLineAt(lines []string) int {
	for i, l := range lines {
		l = strings.TrimSpace(l)
		if rest, ok := strings.CutPrefix(l, "**"); ok {
			if _, after, ok := strings.Cut(rest, "**"); ok {
				l = strings.TrimSpace(after) // past the lead: "" when the verdict is on the next line
			}
		}
		if l == "" {
			continue
		}
		if slices.ContainsFunc(nothingToFixStarts, func(s string) bool { return strings.HasPrefix(l, s) }) {
			return i
		}
		return -1
	}
	return -1
}

// footerData is what the footer template of review p renders with: the
// PR's watch says whether a draft it reviewed waits for a request
// (config.Watch.DraftSkipped), the round whether the PR's next push is
// re-reviewed at all (NoRereview), and the watch whose review request
// starts a round (the operator's login, config.OperatorIdentity: its poll
// login when a gh identity polls, else a gh identity's; the posting login
// when no gh identity is declared), [daemon] quiet_hours when pushes wait.
func (rd *round) footerData(p *postedReview, res *judgeResult) config.FooterData {
	sha := cmp.Or(p.commit, rd.in.TargetSHA)
	w := rd.r.Config.WatchFor(rd.owner + "/" + rd.name)
	_, simplify := rd.r.Config.RoleByNameOrAlias(w, simplifyAlias)
	event := normalizeEvent(p.state)
	if event == "" && res != nil {
		event = normalizeEvent(res.Event)
	}
	request := rd.login
	if w != nil {
		request = cmp.Or(rd.r.Config.OperatorLogin(*w), request)
	}
	return config.FooterData{SHA: sha, Short: sha[:min(len(sha), 10)], Repo: rd.owner + "/" + rd.name, Number: rd.in.PR.Number,
		Login: rd.login, Simplify: simplify, Clean: clean(res), Event: reviewEvent(event),
		PostMerge: rd.in.PostMerge, DeltaCheck: rd.deltaCheck() != nil,
		QuietHours: config.QuietHoursLabel(rd.r.Config.Daemon.QuietHours, rd.r.now()), DraftsSkipped: w != nil && w.DraftSkipped(true),
		NoRereview:   rd.in.NoRereview,
		RequestLogin: request}
}

// clean reports whether the judge's result counts nothing at all: no
// finding of any priority, no earlier finding still open, no
// simplification. Without a result it is false.
func clean(res *judgeResult) bool {
	var sum store.ReviewSummary
	if res == nil || !store.ParseReviewResult([]byte(res.Raw), &sum) {
		return false
	}
	return sum.Findings() == 0 && sum.Open == 0 && sum.Simplifications == 0
}

// reviewEvent is the review event (APPROVE, COMMENT, REQUEST_CHANGES) of a
// review state normalizeEvent returns.
func reviewEvent(state string) string {
	switch state {
	case "APPROVED":
		return "APPROVE"
	case "COMMENTED":
		return "COMMENT"
	case "CHANGES_REQUESTED":
		return "REQUEST_CHANGES"
	}
	return state
}

// withFooter puts footer (footerMarker first) last in body, after a blank
// line: in place of everything from an earlier footerMarker on, else after
// the body. false when body ends with that footer already, or carries a
// footer its judge wrote (oldJudgeFooter), which is left as it is.
func withFooter(body, footer string) (string, bool) {
	const space = "\r\n\t "
	head := body
	if before, _, ok := strings.CutLast(body, footerMarker); ok {
		head = before
	} else if strings.Contains(body, oldJudgeFooter) {
		return body, false
	}
	out := footer
	if head = strings.TrimRight(head, space); head != "" {
		out = head + "\n\n" + footer
	}
	if strings.TrimRight(body, space) == out {
		return body, false
	}
	return out, true
}

// localPathRe matches an absolute path of the review machine: under a temp
// directory or a home directory, not inside a URL or a relative path.
var localPathRe = regexp.MustCompile(`(?:^|[^\w.~/:-])((?:/private)?/(?:tmp|var/folders|Users|home)/[^\s"'` + "`" + `<>()\[\]{}|,;*]*)`)

// localPaths returns the distinct local paths in text, in order: matches of
// localPathRe and any of the literal paths (the checkout, magnum's home).
func localPaths(text string, literal []string) []string {
	var out []string
	add := func(p string) {
		p = strings.TrimRight(p, ".:!?")
		if p != "" && !slices.Contains(out, p) {
			out = append(out, p)
		}
	}
	for _, m := range localPathRe.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, l := range literal {
		if len(l) > 1 && strings.Contains(text, l) && !slices.ContainsFunc(out, func(p string) bool { return strings.HasPrefix(p, l) }) {
			add(l)
		}
	}
	return out
}

// checkLocalPaths scans the posted review's body and inline comments for
// paths of the review machine (the author cannot open them) and records a
// round.local_paths warning; the review stays posted.
func (rd *round) checkLocalPaths(ctx context.Context, p *postedReview) {
	if p == nil || p.id == 0 {
		return
	}
	literal := []string{rd.in.SlotPath, rd.r.Layout.Home, rd.r.Layout.Data(), rd.r.Layout.State()}
	type hit struct {
		Where string   `json:"where"`
		Paths []string `json:"paths"`
	}
	var hits []hit
	if ps := localPaths(p.body, literal); len(ps) > 0 {
		hits = append(hits, hit{"body", ps})
	}
	for _, c := range rd.reviewComments(ctx, p.id) {
		if ps := localPaths(c.body, literal); len(ps) > 0 {
			hits = append(hits, hit{c.where, ps})
		}
	}
	if len(hits) == 0 {
		return
	}
	var parts []string
	for _, h := range hits {
		parts = append(parts, h.Where+": "+strings.Join(h.Paths, ", "))
	}
	text := fmt.Sprintf("review %d shows paths of the review machine, which the author cannot open: %s", p.id, strings.Join(parts, "; "))
	rd.mu.Lock()
	rd.res.Warnings = append(rd.res.Warnings, text)
	rd.mu.Unlock()
	rd.event(ctx, "warn", "round.local_paths", text, map[string]any{"review_id": p.id, "hits": hits})
}

// envFailureRunes clips each failure in a round.environment message: a
// judge quotes its command's output (1.4K characters seen); the event's data
// and the result file keep the whole text.
const envFailureRunes = 300

// environmentFailures records the failures of the review machine the judge
// reported (round.environment): the operator fixes the machine, the author
// never sees them.
func (rd *round) environmentFailures(ctx context.Context, fs []envFailure) {
	if len(fs) == 0 {
		return
	}
	var parts []string
	for _, f := range fs {
		parts = append(parts, textx.Clip(strings.TrimPrefix(f.Cmd+": "+f.Error, ": "), envFailureRunes))
	}
	rd.event(ctx, "warn", "round.environment", fmt.Sprintf("the judge hit %s of the review machine: %s", textx.Count(len(fs), "failure", "failures"), strings.Join(parts, "; ")),
		map[string]any{"failures": fs})
}

// ReviewCommentLister is implemented by a GitHub client that lists a
// review's inline comments (GET .../reviews/{id}/comments). Optional:
// without it only the review body is checked for local paths.
type ReviewCommentLister interface {
	ReviewComments(ctx context.Context, owner, repo string, number int, reviewID int64) ([]github.ReviewComment, error)
}

// commentText is an inline comment's location (path:line) and body.
type commentText struct{ where, body string }

// reviewComments lists the inline comments of review id; none when the
// client cannot list them or the call failed (logged).
func (rd *round) reviewComments(ctx context.Context, id int64) []commentText {
	lister, ok := rd.r.GitHub.(ReviewCommentLister)
	if !ok {
		return nil
	}
	comments, err := lister.ReviewComments(ctx, rd.owner, rd.name, rd.in.PR.Number, id)
	if err != nil {
		rd.logErr(ctx, err, "pipeline: list the comments of review %d: %v", id, err)
		return nil
	}
	out := make([]commentText, 0, len(comments))
	for _, c := range comments {
		where := c.Path
		if c.Line > 0 {
			where = fmt.Sprintf("%s:%d", c.Path, c.Line)
		}
		out = append(out, commentText{where, c.Body})
	}
	return out
}

func joinIDs(ids []int64) string {
	s := make([]string, len(ids))
	for i, id := range ids {
		s[i] = fmt.Sprint(id)
	}
	return strings.Join(s, ", ")
}
