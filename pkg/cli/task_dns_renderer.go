package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/internetworklab/cloudping/pkg/task"
)

type dnsRenderer struct {
	renderBase
	sources map[string]struct{}
}

func newDNSRenderer(out io.Writer, created task.Task) *dnsRenderer {
	r := &dnsRenderer{renderBase: renderBase{created: created, out: out}, sources: make(map[string]struct{}, len(created.Plan.Sources))}
	for _, source := range created.Plan.Sources {
		r.sources[source.SourceID] = struct{}{}
	}
	return r
}

func (r *dnsRenderer) Handle(message task.StreamMessage) error {
	if message.Event == nil {
		return fmt.Errorf("renderer received no event")
	}
	event := *message.Event
	if handled, err := r.handleTaskEvent(event); handled || err != nil {
		return err
	}
	if event.Type != "probe.dns.result.v1" {
		return fmt.Errorf("unsupported probe event type %q", event.Type)
	}
	var payload task.DNSResultPayload
	if err := json.Unmarshal(event.Payload, &payload); err != nil {
		return fmt.Errorf("decode %s payload: %w", event.Type, err)
	}
	if event.Operation == nil || !event.Operation.Final || event.Source == nil || event.Outcome == nil {
		return nil
	}
	if _, ok := r.sources[event.Source.SourceID]; !ok {
		return fmt.Errorf("DNS event refers to unknown source %q", event.Source.SourceID)
	}
	if payload.Query == "" || payload.Resolver == "" || payload.QueryType == "" || payload.Transport == "" {
		return fmt.Errorf("DNS result is missing query, resolver, query_type or transport")
	}
	if payload.ElapsedNS < 0 {
		return fmt.Errorf("DNS result has negative elapsed_ns")
	}
	prefix := event.Source.SourceID + ": "
	rcode := strings.ToUpper(strings.TrimSpace(payload.Rcode))
	if rcode == "" {
		rcode = "-"
	}
	r.printf("%squery=%s type=%s resolver=%s transport=%s", prefix, payload.Query, payload.QueryType, payload.Resolver, payload.Transport)
	if payload.ServerName != "" {
		r.printf(" server_name=%s", payload.ServerName)
	}
	r.printf(" status=%s rcode=%s elapsed=%.3fms\n", event.Outcome.Status, rcode, float64(payload.ElapsedNS)/1e6)
	if len(payload.Answers) == 0 {
		r.printf("%s  answers=-\n", prefix)
	} else {
		for _, answer := range payload.Answers {
			r.printf("%s  answer=%s\n", prefix, answer)
		}
	}
	if payload.AnswersTruncated {
		r.printf("%s  answers_truncated=true\n", prefix)
	}
	if event.Error != nil {
		r.printf("%s  error=%s\n", prefix, event.Error.Message)
	}
	return r.writeErr
}

func (r *dnsRenderer) Finish() error {
	return r.finishTask()
}
