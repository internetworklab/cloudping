//go:build !windows

package cli

import (
	"bytes"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/creack/pty"
	"github.com/internetworklab/cloudping/pkg/task"
)

var terminalEscapeSequence = regexp.MustCompile("\\x1b\\[[0-9;?]*[ -/]*[@-~]|\\x1b[78]")

func TestTraceRendererUsesRealPTYWidth(t *testing.T) {
	master, slave, err := pty.Open()
	if err != nil {
		t.Fatal(err)
	}
	defer master.Close()
	defer slave.Close()
	const width = 47
	if err := pty.Setsize(slave, &pty.Winsize{Rows: 40, Cols: width}); err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	readDone := make(chan error, 1)
	go func() {
		_, err := io.Copy(&output, master)
		readDone <- err
	}()

	created := rendererTask(t, task.KindTraceroute, 1)
	renderer := newTraceRenderer(slave, created)
	if !renderer.interactive || renderer.width != width {
		t.Fatalf("PTY capabilities = interactive %v, width %d", renderer.interactive, renderer.width)
	}
	renderer.Start()
	message := traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1", RDNS: "a-very-long-router-name.example"}}, 1000000)
	if err := renderer.Handle(message); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	if err := slave.Close(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-readDone:
	case <-time.After(5 * time.Second):
		t.Fatal("PTY reader did not finish")
	}
	text := output.String()
	if !strings.Contains(text, "\x1b7") || !strings.Contains(text, "\x1b8") || !strings.Contains(text, "\x1b[?25h") {
		t.Fatalf("PTY local redraw sequences = %q", text)
	}
	if strings.Contains(text, "\x1b[H") || strings.Contains(text, "\x1b[2J") {
		t.Fatalf("PTY renderer cleared the full screen: %q", text)
	}
	plain := strings.ReplaceAll(terminalEscapeSequence.ReplaceAllString(text, ""), "\r", "")
	if !strings.Contains(plain, "...") {
		t.Fatalf("long PTY cell was not truncated:\n%s", plain)
	}
	for _, line := range strings.Split(plain, "\n") {
		if got := displayWidth(line); got > width {
			t.Fatalf("PTY line has width %d > %d: %q", got, width, line)
		}
	}
}
