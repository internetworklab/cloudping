package handlers

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/go-telegram/bot/models"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/internetworklab/cloudping/pkg/taskmock"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func TestCommandHandlerWithRealTaskAPIAndNDJSON(t *testing.T) {
	store := task.NewMemoryStore()
	hub := taskapi.New(store, taskapi.Config{
		Sources:  source.StaticProvider{{SourceID: "mock-source", NodeName: "mock-source", Capabilities: []string{"ping", "traceroute", "dns"}}},
		Executor: &taskmock.Executor{Store: store}, HeartbeatInterval: time.Hour,
	})
	defer hub.Close()
	server := httptest.NewServer(http.StripPrefix("/api", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r = r.WithContext(context.WithValue(r.Context(), pkgutils.CtxKeySubjectId, "telegram-integration"))
		hub.ServeHTTP(w, r)
	})))
	defer server.Close()
	handler := &CommandHandler{Runner: &pkgcli.TaskBatchRunner{Root: pkgcli.TaskCLICmd{HubURL: server.URL}}}
	for _, test := range []struct {
		name    string
		command pkgcli.BatchCommand
		text    string
		want    string
	}{
		{name: "Ping", command: pkgcli.BatchCommandPing, text: "/ping --source=mock-source --transport=ndjson --count=0 --interval=1ms --timeout=10ms 192.0.2.1", want: "1 packets transmitted, 1 received, 0.0% packet loss"},
		{name: "Traceroute", command: pkgcli.BatchCommandTraceroute, text: "/traceroute --source=mock-source --transport=ndjson --count=1 --max-hops=3 --interval=1ms --timeout=10ms 192.0.2.1", want: "hop-2.mock.invalid"},
		{name: "DNS", command: pkgcli.BatchCommandDNS, text: "/dns --source=mock-source --transport=ndjson --count=1 --interval=1ms --timeout=10ms --query-type=txt --resolver=1.1.1.1 example.com", want: "answer=mock TXT answer"},
	} {
		t.Run(test.name, func(t *testing.T) {
			frame := handler.execute(context.Background(), &models.Message{Text: test.text}, test.command)
			if !strings.Contains(frame, test.want) {
				t.Fatalf("frame missing %q:\n%s", test.want, frame)
			}
			for _, forbidden := range []string{"\x1b", "<table", "{\"task_id\""} {
				if strings.Contains(frame, forbidden) {
					t.Fatalf("raw output %q leaked:\n%s", forbidden, frame)
				}
			}
		})
	}
}
