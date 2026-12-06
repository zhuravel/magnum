package rexterm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zhuravel/magnum/internal/terminal"
)

// sendSettle is how long Send waits, in seconds, between the paste and its
// second look at the program's status: time for the program to take the
// paste and, if the paste opened a dialog, to report itself blocked. rex.sleep
// in a script takes seconds (probed: 0.2 waited 0.202 s).
const sendSettle = 0.2

// The calls of Send's batch, in order (sendCalls).
const (
	sendCheck   = iota // the program's status: a blocked record ends the batch
	sendAlive          // the block's process: a block whose process ended, or whose shell alone runs, ends it
	sendPaste          // block.event of the paste
	sendWait           // sendSettle seconds
	sendRecheck        // the status again: a blocked record ends the batch
	sendEnter          // the terminal's write of a carriage return
)

// The payloads of Send's calls.
type (
	pasteEvent struct {
		BlockID string `json:"block_id"`
		Event   struct {
			Type    string `json:"type"`
			Payload struct {
				Text string `json:"text"`
			} `json:"payload"`
		} `json:"event"`
	}
	writeArgs struct {
		BlockID string `json:"block_id"`
		Args    struct {
			Data string `json:"data"`
		} `json:"args"`
	}
)

// sendCalls are Send's calls of text to block id, one batch: the program's
// status, the batch ending if a record of it is blocked; the block's
// process, the batch ending if it ended (processResult.ended: Rex keeps such
// a block, and a paste into it goes nowhere) or if its shell alone runs in
// its foreground (the program the text was for ended: the shell would run
// each line of it as a command); the paste; a wait; the status again, as the
// first time; then one carriage return (Enter). The status and the Enter are
// one script, so a dialog the program reports before the second look keeps
// its Enter: Enter in Claude Code's permission dialog approves it.
func sendCalls(id, text string) []call {
	status := blockCall(methodStatus, id)
	status.UnlessBlocked = true
	alive := blockCall(methodProcess, id)
	alive.UnlessEnded, alive.UnlessShell = true, true
	var paste pasteEvent
	paste.BlockID, paste.Event.Type, paste.Event.Payload.Text = id, "paste", text
	var enter writeArgs
	enter.BlockID, enter.Args.Data = id, "\r"
	return []call{
		sendCheck:   status,
		sendAlive:   alive,
		sendPaste:   {Method: "block.event", Session: true, Payload: paste},
		sendWait:    {Sleep: sendSettle},
		sendRecheck: status,
		sendEnter:   {Method: methodWrite, Session: true, Payload: enter},
	}
}

// Send pastes text into the block as one block.event paste (Rex brackets it
// where the program asked for bracketed paste; where it did not, Rex sends
// each line break as a carriage return, probed, so each line goes as typed)
// and presses Enter once, in one script that refuses a program that reports
// itself blocked (any of its status records) before the paste and again
// before the Enter, a block whose process ended (see List) before the paste,
// ErrGone with nothing typed, and a block whose shell alone runs before the
// paste, ErrNotReady with nothing typed (sendCalls). CheckText takes the text and
// id is a full block id before rex runs. What an error says of the input
// follows the call that ended the batch (sendErr); a learned session id of an
// unbound backend that names no session any more is tried once more by the
// session's label, since then nothing ran (a bound backend's is ErrGone).
func (b *Backend) Send(ctx context.Context, id, text string) error {
	if err := terminal.CheckText(text); err != nil {
		return err
	}
	if err := fullID("block", id); err != nil {
		return err
	}
	res, err := b.batchLearned(ctx, sendCalls(id, text)...)
	if err != nil {
		return redactText(sendRunErr(err), text)
	}
	return redactText(sendErr(res, id), text)
}

// sendRunErr is the error of a Send whose script failed as a whole: Run's
// classes when rex said why (inputErr: certain when it never started, exited
// 2, 3 or 4, or the server refused the request), and uncertain when its
// answer could not be read, since the script ran.
func sendRunErr(err error) error {
	if _, ok := errors.AsType[*Error](err); ok {
		return inputErr(err)
	}
	return typedSome(err)
}

// sendErr is what Send's batch to block id answered: nil when every call ran,
// else the error of the call that ended it. Before the paste nothing was
// typed: a blocked program is ErrBlocked, a block whose process ended
// ErrGone, a block whose shell alone runs ErrNotReady. A paste that failed may have arrived unless Rex refused it
// (mayHaveArrived: a 4xx answer, its check before it acts). After the paste,
// the paste arrived and the Enter may or may not have: ErrUncertain,
// ErrBlocked among them when the program reported itself blocked on the
// paste.
func sendErr(res batchResult, id string) error {
	for i, c := range res.Results {
		switch {
		case !c.stopped():
			continue
		case c.Ended:
			return fmt.Errorf("rexterm: send: %w; nothing was typed", endedBlock(id))
		case c.Shell:
			return fmt.Errorf("rexterm: send: %w: only the shell of block %s runs, which would run the text as commands; nothing was typed",
				terminal.ErrNotReady, id)
		case c.Blocked && i == sendCheck:
			return fmt.Errorf("rexterm: send: %w: the program reports itself blocked on a dialog; nothing was typed", terminal.ErrBlocked)
		case c.Blocked:
			return typedSome(fmt.Errorf("rexterm: send: %w: the program reported itself blocked after the paste arrived; Enter was held back",
				terminal.ErrBlocked))
		}
		e := apiError(c.method, c.Error)
		if i < sendPaste || i == sendPaste && !mayHaveArrived(e) {
			return classify(e)
		}
		return typedSome(classify(e))
	}
	return nil
}

// redactText is redact of a text typed into a pane: the text, each of its
// lines, and each of them as JSON writes it, since the batch carries the
// text so and Rex may quote its request.
func redactText(err error, text string) error {
	plain := append([]string{text}, strings.Split(text, "\n")...)
	secrets := slices.Clone(plain)
	for _, s := range plain {
		if q, err := json.Marshal(s); err == nil {
			secrets = append(secrets, string(q[1:len(q)-1]))
		}
	}
	return redact(err, secrets...)
}
