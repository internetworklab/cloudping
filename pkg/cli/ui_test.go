package cli

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskclient"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
)

func TestCloudPingBannerUsesOnlyRealSemver(t *testing.T) {
	tests := []struct {
		name    string
		version *pkgutils.BuildVersion
		want    string
	}{
		{name: "missing metadata", want: "Welcome to CloudPing!"},
		{name: "empty tags", version: &pkgutils.BuildVersion{}, want: "Welcome to CloudPing!"},
		{name: "describe is not a release tag", version: &pkgutils.BuildVersion{Tags: []string{"v0.4.0-16-g91230c0"}}, want: "Welcome to CloudPing!"},
		{name: "short version is not semver", version: &pkgutils.BuildVersion{Tags: []string{"v0.4"}}, want: "Welcome to CloudPing!"},
		{name: "release tag", version: &pkgutils.BuildVersion{Tags: []string{"v0.4.0"}}, want: "CloudPing v0.4.0"},
		{name: "first valid semver", version: &pkgutils.BuildVersion{Tags: []string{"demo", "v0.3.0-rc"}}, want: "CloudPing v0.3.0-rc"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := cloudPingBanner(test.version); got != test.want {
				t.Fatalf("banner = %q, want %q", got, test.want)
			}
		})
	}
}

func TestMeasurementUIReadyPrecedesFirstResult(t *testing.T) {
	client := &fakeTaskAPIClient{}
	client.subscribe = func(_ context.Context, _ taskclient.Transport, handle func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
		return taskclient.SubscribeReport{}, handle(rendererProbe(t, client.created, "probe.icmp.result.v1", 1, 1, 0, "ok", 1250000))
	}
	cmd := continuousPingCommand()
	cmd.Count = 1
	cmd.Probe.Transport = taskclient.TransportWebRTC
	var output bytes.Buffer
	ui := &cliUI{out: &output}
	if err := cmd.runWithClientUI(context.Background(), client, &output, ui); err != nil {
		t.Fatal(err)
	}
	text := output.String()
	ready := strings.Index(text, "Opening data channel... ok")
	title := strings.Index(text, "PING 192.0.2.1 from S1")
	result := strings.Index(text, "64 bytes from")
	if ready < 0 || title < 0 || result < 0 || ready > title || title > result {
		t.Fatalf("output is not ordered ready -> title -> result:\n%s", text)
	}
}

func TestDynamicAgentProgressStartsBeforeFactory(t *testing.T) {
	var output bytes.Buffer
	ui := &cliUI{out: &output}
	root := &TaskCLICmd{}
	root.dynamicAgentFactory = func(context.Context, *TaskCLICmd) (dynamicAgentHandle, error) {
		if output.String() != "Spawning probe agent... " {
			t.Fatalf("factory started before progress was visible: %q", output.String())
		}
		return fakeDynamicAgentHandle{}, nil
	}
	if err := root.withDynamicSourceProgress(context.Background(), probeFlags{}, func(probe probeFlags) error {
		if len(probe.Source) != 1 || probe.Source[0] != "S1" {
			t.Fatalf("injected sources = %v", probe.Source)
		}
		return nil
	}, ui); err != nil {
		t.Fatal(err)
	}
	if output.String() != "Spawning probe agent... ok\n" {
		t.Fatalf("dynamic agent progress = %q", output.String())
	}
}

type fakeDynamicAgentHandle struct{}

func (fakeDynamicAgentHandle) SourceName() string { return "S1" }
func (fakeDynamicAgentHandle) Close() error       { return nil }

func TestTraceErrorFinalizesLatestFrameAndRestoresCursor(t *testing.T) {
	client := &fakeTaskAPIClient{}
	client.subscribe = func(_ context.Context, _ taskclient.Transport, handle func(task.StreamMessage) error) (taskclient.SubscribeReport, error) {
		if err := handle(rendererProbe(t, client.created, "probe.traceroute.hop.v1", 1, 1, 1, "ok", 1000000)); err != nil {
			return taskclient.SubscribeReport{}, err
		}
		return taskclient.SubscribeReport{}, errors.New("subscription stopped")
	}
	spec := task.Spec{Sources: []task.SourceSpec{{NodeName: "S1"}}, Targets: []task.TargetSpec{{Kind: "host", Input: "192.0.2.1"}}, Count: 1, IntervalMS: 1, PacketTimeoutMS: 100}
	var output bytes.Buffer
	err := runMeasurement(context.Background(), client, task.KindTraceroute, spec, taskclient.TransportWebRTC, func(created task.Task) measurementRenderer {
		renderer := newTraceRendererWithCapabilities(&output, created, outputCapabilities{interactive: true, width: 80})
		return renderer
	})
	if err == nil || !strings.HasSuffix(output.String(), "\x1b[?25h") {
		t.Fatalf("subscription error=%v, output=%q", err, output.String())
	}
	if !strings.Contains(output.String(), "192.0.2.1") {
		t.Fatalf("last model update was not finalized: %q", output.String())
	}
}

func TestTransportFallbackClosesFailedStage(t *testing.T) {
	var output bytes.Buffer
	ui := &cliUI{out: &output}
	ui.transportStart(taskclient.TransportWebRTC)
	ui.transportStart(taskclient.TransportNDJSON)
	ui.transportReady(taskclient.TransportNDJSON)
	want := "Opening data channel... failed\nOpening event stream... ok\n"
	if output.String() != want {
		t.Fatalf("fallback progress = %q, want %q", output.String(), want)
	}
}
