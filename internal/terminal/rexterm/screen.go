package rexterm

import (
	"context"
	"errors"
	"hash/fnv"
	"strconv"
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

// visible is the screen alone, from one vt capture. Rex has no read of the
// screen without the scrollback, but its vt capture ends with every row of
// the screen, blank rows too, one row per screen row also where a line
// wrapped, and on the alternate screen it is that screen alone (probed): so
// the screen is the capture's last rows, as many as the size call says and
// never more. The text is those rows as the text capture writes them
// (plainRow), so text and screen are of one moment. A resize between the
// size call and the capture moves the cut by the rows it added or took.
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
	vt, err := b.capture(ctx, id, true, false)
	if err != nil {
		return "", err
	}
	rows := captureRows(vt, true)
	rows = rows[max(0, len(rows)-size.Rows):]
	if !ansi {
		for i, r := range rows {
			rows[i] = plainRow(r)
		}
	}
	return strings.Join(trimBlank(rows), "\n"), nil
}

// plainRow is a row of the vt capture as the text capture writes it
// (probed): its characters without the style or any other control sequence
// or byte, and a run of cells the vt capture skips (ESC [ n C, how it
// writes blank cells, a tab's among them) as n spaces.
func plainRow(row string) string {
	var out strings.Builder
	for i := 0; i < len(row); {
		switch c := row[i]; {
		case c == 0x1b:
			n, skip := escape(row[i:])
			out.WriteString(strings.Repeat(" ", skip))
			i += n
		case c < 0x20 && c != '\t' || c == 0x7f:
			i++
		default:
			out.WriteByte(c)
			i++
		}
	}
	return out.String()
}

// escape reads the escape sequence s starts with: its length in bytes, and
// the cells it skips (n for ESC [ n C, else 0). A sequence the row ends in
// the middle of runs to its end.
func escape(s string) (n, skip int) {
	if len(s) < 2 {
		return len(s), 0
	}
	switch s[1] {
	case '[': // a control sequence: parameters and intermediates, then its final byte
		j := 2
		for j < len(s) && s[j] >= 0x20 && s[j] <= 0x3f {
			j++
		}
		switch {
		case j == len(s) || s[j] < 0x40 || s[j] > 0x7e:
			return j, 0
		case s[j] == 'C':
			return j + 1, cellsSkipped(s[2:j])
		}
		return j + 1, 0
	case ']', 'P', 'X', '^', '_': // a string (a link, a title): up to BEL or ESC \
		for j := 2; j < len(s); j++ {
			if s[j] == 0x07 {
				return j + 1, 0
			}
			if s[j] == 0x1b && j+1 < len(s) && s[j+1] == '\\' {
				return j + 2, 0
			}
		}
		return len(s), 0
	}
	j := 1 // intermediates (a character set's), then a final byte
	for j < len(s) && s[j] >= 0x20 && s[j] <= 0x2f {
		j++
	}
	if j < len(s) {
		j++
	}
	return j, 0
}

// cellsSkipped is ESC [ n C's n: 1 when it is missing or 0, at most a row's
// worth (maxSkip).
func cellsSkipped(param string) int {
	n, err := strconv.Atoi(param)
	if err != nil || n < 1 {
		return 1
	}
	return min(n, maxSkip)
}

// maxSkip caps the cells one ESC [ n C skips: wider than any screen.
const maxSkip = 1024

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
