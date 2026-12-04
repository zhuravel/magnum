package rexterm

import (
	"context"
	"errors"
	"hash/fnv"
	"strings"
)

// recent is a Recent read (unwrap false) or a RecentUnwrapped one: the last
// lines of the capture (0: all of it), trailing blank rows left out.
func (b *Backend) recent(ctx context.Context, id string, unwrap, ansi bool, lines int) (string, error) {
	out, err := b.capture(ctx, id, ansi, unwrap)
	if err != nil {
		return "", err
	}
	rows := trimBlank(captureRows(out, ansi))
	if lines > 0 && lines < len(rows) {
		rows = rows[len(rows)-lines:]
	}
	return strings.Join(rows, "\n"), nil
}

// visible is the screen alone. Rex has no read of the screen without the
// scrollback, but its vt capture is the scrollback and every row of the
// screen, blank rows too, so the screen starts where the capture has the
// screen's height of rows left; the text capture (which leaves trailing
// blank rows out) has the same rows, read before the vt capture so that
// output between the two can only cut the screen's top, never show history.
func (b *Backend) visible(ctx context.Context, id string, ansi bool) (string, error) {
	res, err := b.batch(ctx, blockCall(methodSize, id))
	if err != nil {
		return "", err
	}
	var size struct {
		Rows int `json:"rows"`
	}
	if err := res.decode(0, &size); err != nil {
		return "", err
	}
	if size.Rows <= 0 {
		return "", errors.New("rexterm: the block reports no screen height")
	}
	var text []byte
	if !ansi {
		if text, err = b.capture(ctx, id, false, false); err != nil {
			return "", err
		}
	}
	vt, err := b.capture(ctx, id, true, false)
	if err != nil {
		return "", err
	}
	rows := captureRows(vt, true)
	start := max(0, len(rows)-size.Rows)
	if !ansi {
		rows = captureRows(text, false)
	}
	if start >= len(rows) {
		return "", nil
	}
	return strings.Join(trimBlank(rows[start:]), "\n"), nil
}

// captureRows are the rows of a capture. The vt format joins rows with CRLF;
// the text format with LF. The CLI ends its output with LF unless it ended
// with one, so a vt capture ending in CRLF ends with a blank row.
func captureRows(out []byte, vt bool) []string {
	s, sep := string(out), "\n"
	if vt {
		sep = "\r\n"
	}
	if !vt || !strings.HasSuffix(s, "\r\n") {
		s = strings.TrimSuffix(s, "\n")
	}
	if s == "" {
		return nil
	}
	return strings.Split(s, sep)
}

// trimBlank leaves out the empty rows at the end.
func trimBlank(rows []string) []string {
	for len(rows) > 0 && rows[len(rows)-1] == "" {
		rows = rows[:len(rows)-1]
	}
	return rows
}

// revision is the text's FNV-1a hash: it moves when the text does.
func revision(text string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(text))
	return h.Sum64()
}
