package handlers

import (
	"context"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/go-telegram/bot/models"
	pkgcli "github.com/internetworklab/cloudping/pkg/cli"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

type fakeTaskClient struct {
	kind task.Kind
	spec task.Spec
}

func (c *fakeTaskClient) Sources(context.Context) ([]source.Info, error) {
	return []source.Info{{NodeName: "S1", Capabilities: []string{"ping", "tcp", "dns"}}}, nil
}

func (c *fakeTaskClient) CreateTask(_ context.Context, kind task.Kind, spec task.Spec) (task.Task, error) {
	c.kind = kind
	c.spec = spec
	return task.NewTask("telegram-task", task.Owner{OwnerID: "subject:test", Subject: "test"}, kind, spec, nil, time.Now())
}

func (c *fakeTaskClient) CancelTask(context.Context, string) error { return nil }

func (c *fakeTaskClient) SubscribeWithProgress(_ context.Context, _ string, transport taskclient.Transport, _ func(task.StreamMessage) error, progress taskclient.SubscribeProgress) (taskclient.SubscribeReport, error) {
	if progress.OnStart != nil {
		progress.OnStart(transport)
	}
	if progress.OnReady != nil {
		progress.OnReady(transport)
	}
	return taskclient.SubscribeReport{}, nil
}

func TestCommandHandlerProducesBoundedPlainTextFrame(t *testing.T) {
	client := &fakeTaskClient{}
	handler := &CommandHandler{Runner: &pkgcli.TaskBatchRunner{Client: client}}
	terminal, err := handler.terminal()
	if err != nil {
		t.Fatal(err)
	}
	width, height := terminal.TerminalSize()
	if width != 100 || height != 256 {
		t.Fatalf("Telegram terminal size = %dx%d", width, height)
	}
	message := &models.Message{Text: "/ping --count=0 --source=S1 192.0.2.1"}
	frame := handler.execute(context.Background(), message, pkgcli.BatchCommandPing)
	if client.spec.Count != 1 {
		t.Fatalf("continuous count was not bounded: %+v", client.spec)
	}
	if !strings.Contains(frame, "PING 192.0.2.1 from S1") {
		t.Fatalf("Ping frame = %q", frame)
	}
	for _, forbidden := range []string{"\x1b", "<pre>", "<table", "{\""} {
		if strings.Contains(frame, forbidden) {
			t.Fatalf("raw markup leaked into Telegram frame %q: %q", forbidden, frame)
		}
	}
}

func TestCommandHandlerRejectsServerRootFlags(t *testing.T) {
	client := &fakeTaskClient{}
	handler := &CommandHandler{Runner: &pkgcli.TaskBatchRunner{Client: client}}
	message := &models.Message{Text: "/ping --token-from-env=SECRET 192.0.2.1"}
	frame := handler.execute(context.Background(), message, pkgcli.BatchCommandPing)
	if !strings.Contains(frame, "Error:") || !strings.Contains(frame, "unknown flag") {
		t.Fatalf("root flag response = %q", frame)
	}
	if client.spec.Targets != nil {
		t.Fatal("invalid root flag reached CreateTask")
	}
}

func TestCommandHandlerTCPPingUsesBoundedSharedRunner(t *testing.T) {
	client := &fakeTaskClient{}
	handler := &CommandHandler{Runner: &pkgcli.TaskBatchRunner{Client: client}}
	message := &models.Message{Text: "/ping --tcp --count=99 --source=S1 example.com:443"}
	frame := handler.execute(context.Background(), message, pkgcli.BatchCommandPing)
	if client.spec.L4PacketType != "tcp" || client.spec.Count != 5 || len(client.spec.Targets) != 1 || client.spec.Targets[0].Input != "example.com:443" {
		t.Fatalf("Telegram TCP spec = %+v", client.spec)
	}
	if !strings.Contains(frame, "TCP PING example.com:443 from S1") {
		t.Fatalf("Telegram TCP frame = %q", frame)
	}
	usage := handler.GetPingUsage()
	if !strings.Contains(usage, "--tcp") || !strings.Contains(usage, "HOST:PORT") {
		t.Fatalf("Telegram Ping usage = %q", usage)
	}
}

func TestCommandHandlerDNSUsesBoundedSharedRunner(t *testing.T) {
	client := &fakeTaskClient{}
	handler := &CommandHandler{Runner: &pkgcli.TaskBatchRunner{Client: client}}
	message := &models.Message{Text: "/dns --count=99 --query-type=txt --source=S1 --resolver=1.1.1.1 example.com"}
	frame := handler.execute(context.Background(), message, pkgcli.BatchCommandDNS)
	if client.kind != task.KindDNS || client.spec.Count != 5 || len(client.spec.Targets) != 1 || client.spec.Targets[0].Input != "example.com" {
		t.Fatalf("Telegram DNS kind/spec = %q %+v", client.kind, client.spec)
	}
	if client.spec.DNS == nil || client.spec.DNS.QueryType != task.DNSQueryTypeTXT || client.spec.DNS.Transport != task.DNSTransportUDP || len(client.spec.DNS.Resolvers) != 1 || client.spec.DNS.Resolvers[0].Address != "1.1.1.1" {
		t.Fatalf("Telegram DNS parameters = %+v", client.spec.DNS)
	}
	if strings.Contains(frame, "Error:") {
		t.Fatalf("Telegram DNS frame = %q", frame)
	}
	usage := handler.GetDNSUsage()
	for _, expected := range []string{"--resolver", "--query-type", "--dns-transport", "TARGET"} {
		if !strings.Contains(usage, expected) {
			t.Fatalf("Telegram DNS usage %q missing %q", usage, expected)
		}
	}
}

func TestCommandHandlerDNSRejectsMultipleQueryNames(t *testing.T) {
	client := &fakeTaskClient{}
	handler := &CommandHandler{Runner: &pkgcli.TaskBatchRunner{Client: client}}
	message := &models.Message{Text: "/dns --resolver=1.1.1.1 one.example two.example"}
	frame := handler.execute(context.Background(), message, pkgcli.BatchCommandDNS)
	if client.kind != "" || !strings.Contains(frame, "Error:") || !strings.Contains(frame, "exactly one query name") {
		t.Fatalf("Telegram DNS error = %q, created kind = %q", frame, client.kind)
	}
}

func TestTelegramMessageHonorsRuneLimitAndUTF16Entities(t *testing.T) {
	params := plainTextMessageParams(42, 7, strings.Repeat("🙂", 5000))
	if !utf8.ValidString(params.Text) || len([]rune(params.Text)) > 4096 || telegramUTF16Length(params.Text) > 4096 {
		t.Fatalf("invalid truncated text: runes=%d valid=%v", len([]rune(params.Text)), utf8.ValidString(params.Text))
	}
	if !strings.HasSuffix(params.Text, "\n... [output truncated]") {
		t.Fatalf("missing truncation marker")
	}
	if params.ParseMode != "" {
		t.Fatalf("parse mode = %q, want plain text", params.ParseMode)
	}
	if len(params.Entities) != 1 || params.Entities[0].Length != telegramUTF16Length(params.Text) {
		t.Fatalf("entities = %+v", params.Entities)
	}
	if got := telegramUTF16Length("A🙂B"); got != 4 {
		t.Fatalf("UTF-16 length = %d, want 4", got)
	}
	if params.Entities[0].Length <= len([]rune(params.Text)) {
		t.Fatal("emoji did not exercise UTF-16 entity length")
	}
	ascii := plainTextMessageParams(42, 0, strings.Repeat("a", 5000))
	if len([]rune(ascii.Text)) != 4096 || ascii.Entities[0].Length != 4096 {
		t.Fatalf("ASCII boundary = %d runes, %d UTF-16 units", len([]rune(ascii.Text)), ascii.Entities[0].Length)
	}
}

func TestPrepareTelegramTextNeverReturnsEmptyMessage(t *testing.T) {
	if got := prepareTelegramText(" \n\t"); got != "(no output)" {
		t.Fatalf("blank response = %q", got)
	}
}

func TestFormatBuildVersionIsHumanTextNotJSON(t *testing.T) {
	head := "abcdef"
	text := formatBuildVersion(&pkgutils.BuildVersion{HEAD: &head, Tags: []string{"v1.2.3"}})
	if !strings.Contains(text, "HEAD: abcdef") || !strings.Contains(text, "tags: v1.2.3") {
		t.Fatalf("version text = %q", text)
	}
	if strings.Contains(text, "{") || strings.Contains(text, "\"HEAD\"") {
		t.Fatalf("JSON leaked into version text: %q", text)
	}
}
