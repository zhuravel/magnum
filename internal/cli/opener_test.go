package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"testing"

	"github.com/zhuravel/magnum/internal/execx"
	"github.com/zhuravel/magnum/internal/opener"
	"github.com/zhuravel/magnum/internal/paths"
	"github.com/zhuravel/magnum/internal/store/storetest"
)

// Off macOS the screens' b and t have your own machine open the page while
// it is connected, and say what to do once it is not.
func TestOffMacOSYourConnectedMachineOpensThePage(t *testing.T) {
	storetest.Serial(t)
	t.Cleanup(execx.SetHostOS("linux"))
	dir, err := os.MkdirTemp("/tmp", "opn") //nolint:usetesting // t.TempDir is too long for a socket
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	l := paths.Layout{StateDir: dir}
	inR, inW := io.Pipe()
	outR, outW := io.Pipe()
	code := make(chan int, 1)
	go func() {
		code <- runOpener(t.Context(), &Context{Layout: l, Stdout: outW, Stderr: io.Discard}, inR)
		_ = outW.Close()
	}()
	lines := bufio.NewScanner(outR)
	if !lines.Scan() { // hello
		t.Fatalf("no first line; exit %d", <-code)
	}
	opened := make(chan string, 1)
	go func() {
		for lines.Scan() {
			var ln opener.Line
			_ = json.Unmarshal(lines.Bytes(), &ln)
			opened <- ln.Open
			fmt.Fprintf(inW, "{\"id\":%d,\"ok\":true}\n", ln.ID)
		}
	}()
	const page = "https://github.com/example/shop/pull/83"
	if err := actOpenURL(context.Background(), nil, l, page); err != nil {
		t.Fatal(err)
	}
	if got := <-opened; got != page {
		t.Fatalf("your machine was asked for %q", got)
	}
	_ = inW.Close()
	if c := <-code; c != 0 {
		t.Fatalf("exit %d at the end of the connection", c)
	}
	if err := actOpenURL(context.Background(), nil, l, page); err == nil {
		t.Fatal("a page opened without a connection")
	}
}
