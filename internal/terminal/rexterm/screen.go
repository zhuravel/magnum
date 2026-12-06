package rexterm

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"strconv"
	"strings"

	"github.com/zhuravel/magnum/internal/terminal"
)

// tailScript reads the end of a block's output in one rex process: the
// block's size when asked, the format of its output with a max_bytes so small
// that Rex keeps the rendered output as a result and answers its length
// (total), blob_read of that result from back bytes before its end, as much
// as one reply holds, and the size again when asked. A format whose output
// fits max_bytes (an empty one) is the output whole. The first call that
// fails ends the script with its error and its method.
const tailScript = `local a, sid = rex.args, rex.session_id
local function call(m, args)
  return rex.call("com.superlogical.terminal." .. m, {session_id = sid, block_id = a.block_id, args = args})
end
local function failed(m, e) return {error = e, method = "com.superlogical.terminal." .. m} end
local out = {}
if a.size then
  local r, e = call("size", {})
  if e then return failed("size", e) end
  out.size = r
end
local f, e = call("format", a.format)
if e then return failed("format", e) end
if f.id then
  out.offset = math.max(0, f.total - a.back)
  local r, e2 = call("blob_read", {id = f.id, offset = out.offset, max_bytes = a.max_bytes})
  if e2 then return failed("blob_read", e2) end
  out.content, out.eof = r.data, r.eof
else
  out.offset, out.content, out.eof = 0, f.content, true
end
if a.size then
  local r, e3 = call("size", {})
  if e3 then return failed("size", e3) end
  out.size_after = r
end
return out
`

// The bounds of a read of the end of the output.
const (
	// maxReply is blob_read's largest reply (probed: 960 KiB as JSON
	// writes the data): a tail that does not fit it is not read in parts.
	maxReply = 960 << 10
	// minBack and backPerLine are the first tail of a read of lines: 256
	// bytes a line, 2 KiB at least.
	minBack     = 2 << 10
	backPerLine = 256
	// screenBack is the first tail of a read of the screen.
	screenBack = 32 << 10
	// growth is how many times longer each next tail is, tailTries how many
	// tails a read takes before it reads the whole output.
	growth    = 4
	tailTries = 5
	// resizeTries are the reads of a screen whose size changed during them.
	resizeTries = 3
	// dropTries are the reads of a tail whose result Rex dropped.
	dropTries = 3
)

// tailSpec is tailScript's arguments.
type tailSpec struct {
	Back     int        `json:"back"`
	BlockID  string     `json:"block_id"`
	Format   formatArgs `json:"format"`
	MaxBytes int        `json:"max_bytes"`
	Size     bool       `json:"size,omitempty"`
}

// formatArgs are the format method's arguments: max_bytes 1 renders the
// output into a result Rex keeps, its first byte the only one it answers.
type formatArgs struct {
	Format   string `json:"format"`
	MaxBytes int    `json:"max_bytes"`
	Unwrap   bool   `json:"unwrap"`
}

// formatOf is the format of a read: vt with ANSI, text without.
func formatOf(ansi, unwrap bool) formatArgs {
	f := formatArgs{Format: "text", MaxBytes: 1, Unwrap: unwrap}
	if ansi {
		f.Format = "vt"
	}
	return f
}

// tailRead is tailScript's answer: the tail (Content, from Offset; EOF when
// it reaches the output's end), the sizes around it, or the error that ended
// the script and its call's method.
type tailRead struct {
	Size      screenSize `json:"size"`
	SizeAfter screenSize `json:"size_after"`
	Offset    int        `json:"offset"`
	Content   string     `json:"content"`
	EOF       bool       `json:"eof"`
	Error     string     `json:"error"`
	Method    string     `json:"method"`
}

type screenSize struct {
	Rows int `json:"rows"`
}

// rows are the tail's rows (the vt format joins them with CRLF, the text
// format with LF), the first left out when the tail starts inside the
// output: it may be the end of a row, or bytes of a character Rex read as
// U+FFFD.
func (t tailRead) rows(vt bool) []string {
	if t.Content == "" {
		return nil
	}
	sep := "\n"
	if vt {
		sep = "\r\n"
	}
	rows := strings.Split(t.Content, sep)
	if t.Offset > 0 {
		rows = rows[1:]
	}
	return rows
}

// errDropped marks a tail whose result Rex dropped between its format and
// its blob_read: it keeps a few results per block (probed: 4), so reads of
// one pane at once can push one out.
var errDropped = errors.New("rex dropped the rendered output before it was read")

// tail is tailScript of spec, once more by the session's label when a learned
// id of an unbound backend names no session any more (retryByLabel), and
// again when Rex dropped its result
// (dropTries in all; then ErrUnavailable, a busy server, never ErrGone).
func (b *Backend) tail(ctx context.Context, spec tailSpec) (tailRead, error) {
	var err error
	for range dropTries {
		var t tailRead
		if t, err = b.tailOnce(ctx, spec); !errors.Is(err, errDropped) {
			return t, err
		}
	}
	return tailRead{}, fmt.Errorf("rexterm: read: %d tries: %w", dropTries, err)
}

func (b *Backend) tailOnce(ctx context.Context, spec tailSpec) (tailRead, error) {
	s := b.target()
	out, err := b.doIn(ctx, s, tailScript, spec)
	if b.retryByLabel(s, err) {
		out, err = b.doIn(ctx, b.ep.Name, tailScript, spec)
	}
	if err != nil {
		return tailRead{}, err
	}
	var t tailRead
	if err := json.Unmarshal(out, &t); err != nil {
		return tailRead{}, fmt.Errorf("rexterm: reading rex's answer: %w", err)
	}
	if t.Error == "" {
		return t, nil
	}
	e := apiError(cmp.Or(t.Method, "do"), t.Error)
	if t.Method == methodBlobRead && e.Code == "not_found" {
		return tailRead{}, classed(e, []error{terminal.ErrUnavailable, errDropped})
	}
	return tailRead{}, classify(e)
}

// recent is a Recent read (unwrap false) or a RecentUnwrapped one: the last
// lines of the output (0: all of it, by `rex capture`), blank rows at its end
// left out. The tail starts 256 bytes a line from the end (2 KiB at least)
// and grows four times each try until it holds the lines or starts at the
// output's start; a tail longer than one reply, or one still short after
// tailTries, gives way to the whole output by `rex capture`.
func (b *Backend) recent(ctx context.Context, id string, unwrap, ansi bool, lines int) (string, error) {
	if lines <= 0 {
		return b.captured(ctx, id, unwrap, ansi, 0)
	}
	spec := tailSpec{BlockID: id, Back: max(minBack, min(lines, maxReply)*backPerLine), Format: formatOf(ansi, unwrap), MaxBytes: maxReply}
	for range tailTries {
		t, err := b.tail(ctx, spec)
		if err != nil {
			return "", err
		}
		if !t.EOF {
			break
		}
		if rows := trimBlank(t.rows(ansi)); len(rows) >= lines || t.Offset == 0 {
			return strings.Join(rows[max(0, len(rows)-lines):], "\n"), nil
		}
		spec.Back *= growth
	}
	return b.captured(ctx, id, unwrap, ansi, lines)
}

// captured is the last lines of the whole output by `rex capture` (0: all of
// it), blank rows at its end left out.
func (b *Backend) captured(ctx context.Context, id string, unwrap, ansi bool, lines int) (string, error) {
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

// visible is the screen alone, from the vt format's end. Rex has no read of
// the screen without the scrollback, but its vt format ends with every row of
// the screen, blank rows too, one row per screen row also where a line
// wrapped, and on the alternate screen it is that screen alone (probed): so
// the screen is the format's last rows, as many as the size says and never
// more. The size is read before and after the format in one script, and the
// screen read again when they differ (screenOnce). The tail starts 32 KiB
// from the end and grows as recent's does; past one reply or tailTries, the
// rows are the vt capture's. The text is those rows as the text format writes
// them (plainRow), so text and screen are of one moment.
func (b *Backend) visible(ctx context.Context, id string, ansi bool) (string, error) {
	spec := tailSpec{BlockID: id, Back: screenBack, Format: formatOf(true, false), MaxBytes: maxReply, Size: true}
	height := 0
	for range tailTries {
		t, h, err := b.screenOnce(ctx, spec)
		if err != nil {
			return "", err
		}
		height = h
		if !t.EOF {
			break
		}
		if rows := t.rows(true); len(rows) >= h || t.Offset == 0 {
			return screenText(rows, h, ansi), nil
		}
		spec.Back *= growth
	}
	out, err := b.capture(ctx, id, true, false)
	if err != nil {
		return "", err
	}
	return screenText(captureRows(out, true), height, ansi), nil
}

// screenOnce is a tail of the vt format and the screen's height, read again
// while the height changed during the read (a split halves it, a person
// resizes the app), resizeTries reads in all; a height that never settles is
// the smaller of the last read's two, so no row above the screen shows.
func (b *Backend) screenOnce(ctx context.Context, spec tailSpec) (tailRead, int, error) {
	var t tailRead
	for range resizeTries {
		var err error
		if t, err = b.tail(ctx, spec); err != nil {
			return tailRead{}, 0, err
		}
		if t.Size.Rows == t.SizeAfter.Rows {
			break
		}
	}
	h := min(t.Size.Rows, t.SizeAfter.Rows)
	if h <= 0 {
		return tailRead{}, 0, errors.New("rexterm: the block reports no screen height")
	}
	return t, h, nil
}

// screenText is the screen in rows of the vt format: their last height rows,
// as the text format writes them unless ansi, blank rows at the end left out.
func screenText(rows []string, height int, ansi bool) string {
	rows = rows[max(0, len(rows)-height):]
	if !ansi {
		for i, r := range rows {
			rows[i] = plainRow(r)
		}
	}
	return strings.Join(trimBlank(rows), "\n")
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
