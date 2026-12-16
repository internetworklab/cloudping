package cli

import (
	"context"
	"testing"
	"time"
)

func TestIPInfoRegisterUsesEmptyClientICE(t *testing.T) {
	cmd := &IPInfoRegisterCmd{SignalingTimeout: 5 * time.Second}
	config, err := cmd.rtcConfiguration(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(config.Configuration.ICEServers) != 0 || config.SignalingTimeout != 5*time.Second {
		t.Fatalf("provider config = %+v", config)
	}
}
