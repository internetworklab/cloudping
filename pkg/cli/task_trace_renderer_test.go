package cli

import (
	"bytes"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/internetworklab/cloudping/pkg/task"
)

func TestTraceRendererNonTTYWritesOneFinalTable(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 2)
	var output bytes.Buffer
	renderer := newTraceRendererWithCapabilities(&output, created, outputCapabilities{width: 120})
	add := func(message task.StreamMessage) {
		t.Helper()
		if err := renderer.Handle(message); err != nil {
			t.Fatal(err)
		}
	}
	add(traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1", RDNS: "one.example"}}, 1000000))
	add(traceProbe(t, created, 2, 2, 1, "timeout", false, nil))
	if output.Len() != 0 {
		t.Fatalf("non-TTY emitted partial frames: %q", output.String())
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, expected := range []string{"traceroute to 192.0.2.1 from S1, 30 hops max", "RTTs (Last Min/Avg/Max)", "one.example", "[TIMEOUT]", "1/2/50%"} {
		if !strings.Contains(text, expected) {
			t.Errorf("final table missing %q:\n%s", expected, text)
		}
	}
	if strings.Contains(text, "\x1b") {
		t.Fatalf("non-TTY output contains ANSI: %q", text)
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	if output.String() != text {
		t.Fatal("Finish duplicated the final table")
	}
}

func TestTraceRendererInteractiveRedrawsOnlyPanel(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 2)
	var output bytes.Buffer
	renderer := newTraceRendererWithCapabilities(&output, created, outputCapabilities{interactive: true, width: 100})
	now := time.Unix(100, 0)
	renderer.now = func() time.Time { return now }
	renderer.Start()
	initial := output.String()
	if !strings.Contains(initial, "\x1b7\x1b[?25l") || !strings.Contains(initial, "RTTs (Last Min/Avg/Max)") {
		t.Fatalf("initial frame = %q", initial)
	}
	now = now.Add(51 * time.Millisecond)
	if err := renderer.Handle(traceProbe(t, created, 1, 1, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.1", RDNS: "one.example"}}, 1000000)); err != nil {
		t.Fatal(err)
	}
	firstResult := output.String()
	if !strings.Contains(firstResult, "\x1b8\x1b[0J") || !strings.Contains(firstResult, "one.example") {
		t.Fatalf("first result frame = %q", firstResult)
	}
	if err := renderer.Handle(traceProbe(t, created, 2, 2, 1, "ok", false, []task.ProbeReply{{Peer: "192.0.2.2"}}, 2000000)); err != nil {
		t.Fatal(err)
	}
	if output.String() != firstResult {
		t.Fatal("interactive redraw was not throttled")
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	for _, forbidden := range []string{"\x1b[H", "\x1b[2J"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("interactive renderer clears the whole screen: %q", text)
		}
	}
	if !strings.Contains(text, "192.0.2.2") || !strings.HasSuffix(text, "\x1b[?25h") {
		t.Fatalf("final frame or cursor restore missing: %q", text)
	}
}

func TestTraceRendererClampsAndSanitizesTitleAndIssues(t *testing.T) {
	created := rendererTask(t, task.KindTraceroute, 1)
	created.Plan.Targets[0].Input = strings.Repeat("long-target.", 20)
	created.Plan.Sources[0].SourceID = "source\n\x1b[31m" + strings.Repeat("s", 40)
	var output bytes.Buffer
	renderer := newTraceRendererWithCapabilities(&output, created, outputCapabilities{width: 20})
	message := traceProbe(t, created, 1, 1, 1, "error", false, nil)
	message.Event.Error = &task.Error{Message: "bad\n\x1b[31m" + strings.Repeat("issue", 30), Scope: "cell"}
	if err := renderer.Handle(message); err != nil {
		t.Fatal(err)
	}
	if err := renderer.Finish(); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	if strings.Contains(text, "\x1b") || !strings.Contains(text, "...") {
		t.Fatalf("frame was not sanitized and truncated: %q", text)
	}
	for _, line := range strings.Split(text, "\n") {
		if got := displayWidth(line); got > 20 {
			t.Fatalf("frame line has width %d > 20: %q", got, line)
		}
		for _, r := range line {
			if unicode.IsControl(r) {
				t.Fatalf("frame line contains control %q: %q", r, line)
			}
		}
	}
}
