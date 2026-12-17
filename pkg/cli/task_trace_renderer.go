package cli

import (
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/internetworklab/cloudping/pkg/task"
)

type traceRenderer struct {
	renderBase
	model       *routeModel
	interactive bool
	width       int
	startOnce   sync.Once
	started     bool
	finished    bool
	lastRedraw  time.Time
	now         func() time.Time
}

func newTraceRenderer(out io.Writer, created task.Task) *traceRenderer {
	capabilities := detectOutputCapabilities(out)
	return newTraceRendererWithCapabilities(out, created, capabilities)
}

func newTraceRendererWithCapabilities(out io.Writer, created task.Task, capabilities outputCapabilities) *traceRenderer {
	width := capabilities.width
	if width <= 0 {
		width = defaultOutputWidth
	}
	return &traceRenderer{
		renderBase: renderBase{created: created, out: out},
		model:      newRouteModel(created), interactive: capabilities.interactive, width: width, now: time.Now,
	}
}

func (r *traceRenderer) Start() {
	r.startOnce.Do(func() {
		if r.interactive {
			r.redraw(true)
		}
	})
}

func (r *traceRenderer) Handle(message task.StreamMessage) error {
	r.Start()
	if message.Event == nil {
		return fmt.Errorf("renderer received no event")
	}
	event := *message.Event
	if handled, err := r.handleTaskEvent(event); handled || err != nil {
		return err
	}
	record, err := routeRecordFromEvent(event)
	if err != nil {
		return err
	}
	if err := r.model.Add(record); err != nil {
		return err
	}
	if r.interactive {
		r.redraw(false)
	}
	return r.writeErr
}

func (r *traceRenderer) frame() string {
	var frame strings.Builder
	target := r.created.Plan.Targets[0].Input
	for index, source := range r.created.Plan.Sources {
		if index > 0 {
			frame.WriteByte('\n')
		}
		title := fmt.Sprintf("traceroute to %s from %s, %d hops max", target, source.SourceID, r.created.Plan.Effective.MaxHops)
		frame.WriteString(truncateDisplayWidth(sanitizeTextTableCell(title), r.width))
		frame.WriteByte('\n')
		sourceModel := r.model.sources[source.SourceID]
		frame.WriteString(routeTable(sourceModel).Render(r.width))
		for _, issue := range sourceModel.issues {
			line := fmt.Sprintf("! sample %d hop %d: %s", issue.sample, issue.hop, issue.text)
			frame.WriteString(truncateDisplayWidth(sanitizeTextTableCell(line), r.width))
			frame.WriteByte('\n')
		}
	}
	return frame.String()
}

func (r *traceRenderer) redraw(force bool) {
	if !r.interactive || r.writeErr != nil {
		return
	}
	if !force && !r.lastRedraw.IsZero() && r.now().Sub(r.lastRedraw) < 50*time.Millisecond {
		return
	}
	if r.started {
		r.printf("\x1b8\x1b[0J")
	} else {
		r.printf("\x1b7\x1b[?25l")
		r.started = true
	}
	r.printf("%s", r.frame())
	r.lastRedraw = r.now()
}

func (r *traceRenderer) restoreCursor() {
	if r.interactive && r.started {
		r.printf("\x1b[?25h")
		r.started = false
	}
}

func (r *traceRenderer) Finish() error {
	r.Start()
	if !r.finished {
		if r.interactive {
			r.redraw(true)
		} else {
			r.printf("%s", r.frame())
		}
		r.restoreCursor()
		r.finished = true
	}
	return r.finishTask()
}
