package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	pkgauth "github.com/internetworklab/cloudping/pkg/auth"
	"github.com/internetworklab/cloudping/pkg/mcpserver"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.mongodb.org/mongo-driver/v2/mongo"
	"go.mongodb.org/mongo-driver/v2/mongo/options"
)

const (
	mcpProcessJWTEnv   = "CLOUDPING_MCP_PROCESS_TEST_JWT_SECRET"
	mcpProcessMongoEnv = "CLOUDPING_MCP_PROCESS_TEST_MONGODB_URI"
)

type mcpProcessLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *mcpProcessLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *mcpProcessLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type mcpProcess struct {
	cmd     *exec.Cmd
	done    chan struct{}
	waitErr error
}

func (p *mcpProcess) stop(t *testing.T) {
	t.Helper()
	select {
	case <-p.done:
		if p.waitErr != nil {
			t.Errorf("globalping hub exited unexpectedly: %v", p.waitErr)
		}
		return
	default:
	}

	if err := p.cmd.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
		t.Errorf("interrupt globalping hub process %d: %v", p.cmd.Process.Pid, err)
	}
	timer := time.NewTimer(10 * time.Second)
	defer timer.Stop()
	select {
	case <-p.done:
	case <-timer.C:
		select {
		case <-p.done:
		default:
			if err := p.cmd.Process.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
				t.Errorf("kill globalping hub process %d: %v", p.cmd.Process.Pid, err)
			}
			<-p.done
		}
	}
	if p.waitErr != nil {
		t.Errorf("globalping hub shutdown: %v", p.waitErr)
	}
}

type mcpProcessBearerTransport struct {
	token string
}

func (transport mcpProcessBearerTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	request = request.Clone(request.Context())
	request.Header.Set("Authorization", "Bearer "+transport.token)
	return http.DefaultTransport.RoundTrip(request)
}

func mcpProcessRandom(t *testing.T, size int) []byte {
	t.Helper()
	value := make([]byte, size)
	if _, err := rand.Read(value); err != nil {
		t.Fatalf("generate random test value: %v", err)
	}
	return value
}

func mcpProcessToken(t *testing.T, secret []byte, subject string) string {
	t.Helper()
	now := time.Now().UTC()
	claims, err := pkgauth.NewMapClaims(&pkgauth.CustomClaimType{RegisteredClaims: jwt.RegisteredClaims{
		Issuer: "mcp-process-acceptance", Subject: subject, ID: subject + "-session",
		IssuedAt: jwt.NewNumericDate(now), ExpiresAt: jwt.NewNumericDate(now.Add(10 * time.Minute)),
	}})
	if err != nil {
		t.Fatalf("create MCP process JWT claims: %v", err)
	}
	issuer := pkgauth.NewStaticKeyJWTIssuer(pkgauth.NewStaticSecretProvider(secret), "mcp-process-acceptance")
	token, err := issuer.IssueToken(context.Background(), claims)
	if err != nil {
		t.Fatalf("issue MCP process JWT: %v", err)
	}
	return token
}

func waitForMCPProcessReady(ctx context.Context, process *mcpProcess, endpoint, token string) error {
	client := &http.Client{
		Transport: mcpProcessBearerTransport{token: token},
		Timeout:   time.Second,
	}
	for {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint+"/api/version", nil)
		if err != nil {
			return err
		}
		resp, requestErr := client.Do(req)
		if requestErr == nil {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}

		select {
		case <-process.done:
			return fmt.Errorf("hub exited before becoming ready: %v", process.waitErr)
		case <-ctx.Done():
			if requestErr != nil {
				return fmt.Errorf("hub did not become ready: %w (last request error: %v)", ctx.Err(), requestErr)
			}
			return fmt.Errorf("hub did not become ready: %w", ctx.Err())
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func assertMCPProcessUnauthorized(t *testing.T, endpoint, token string) {
	t.Helper()
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`)
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", mcpserver.ProtocolVersion)
	req.Header.Set("Mcp-Method", "server/discover")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 5 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("send unauthorized MCP request: %v", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("MCP request with token present = %t returned HTTP %d, want %d", token != "", resp.StatusCode, http.StatusUnauthorized)
	}
}

func TestMCPHubProcessAcceptance(t *testing.T) {
	mongoURI := strings.TrimSpace(os.Getenv("CLOUDPING_TEST_MONGODB_URI"))
	if mongoURI == "" {
		t.Skip("CLOUDPING_TEST_MONGODB_URI is not set; run this acceptance test via e2e/run-mongodb.sh")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	repoRoot, err := filepath.Abs("..")
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	tempDir := t.TempDir()
	binaryPath := filepath.Join(tempDir, "globalping")
	build := exec.CommandContext(ctx, "go", "build", "-o", binaryPath, "./cmd/globalping")
	build.Dir = repoRoot
	if output, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build real globalping binary: %v\n%s", err, output)
	}

	logs := &mcpProcessLogBuffer{}
	t.Cleanup(func() {
		if t.Failed() && logs.String() != "" {
			t.Logf("globalping hub output:\n%s", logs.String())
		}
	})

	secret := []byte(hex.EncodeToString(mcpProcessRandom(t, 32)))
	token := mcpProcessToken(t, secret, "owner")
	wrongToken := mcpProcessToken(t, mcpProcessRandom(t, 32), "owner")
	databaseName := "cloudping_mcp_process_" + hex.EncodeToString(mcpProcessRandom(t, 12))
	mongoClient, err := mongo.Connect(options.Client().ApplyURI(mongoURI))
	if err != nil {
		t.Fatalf("connect to test MongoDB: %v", err)
	}
	t.Cleanup(func() {
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cleanupCancel()
		if err := mongoClient.Database(databaseName).Drop(cleanupCtx); err != nil {
			t.Errorf("drop random MongoDB database %s: %v", databaseName, err)
		}
		if err := mongoClient.Disconnect(cleanupCtx); err != nil {
			t.Errorf("disconnect test MongoDB client: %v", err)
		}
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("reserve random loopback HTTP port: %v", err)
	}
	listenAddress := listener.Addr().String()
	if err := listener.Close(); err != nil {
		t.Fatalf("release random loopback HTTP port: %v", err)
	}

	cmd := exec.Command(binaryPath, "hub",
		"--public-http-listen-address="+listenAddress,
		"--mtls-websocket-listen-address=",
		"--mtls-quic-listen-address=",
		"--jwt-quic-listen-address=",
		"--jwt-auth-secret-from-env="+mcpProcessJWTEnv,
		"--allow-anonymous=false",
		"--mongodb-uri-from-env="+mcpProcessMongoEnv,
		"--mongodb-database="+databaseName,
		"--task-executor=mock",
		"--mock-task-source=mock-source",
	)
	cmd.Dir = tempDir
	cmd.Env = append(os.Environ(),
		mcpProcessJWTEnv+"="+string(secret),
		mcpProcessMongoEnv+"="+mongoURI,
	)
	cmd.Stdout = logs
	cmd.Stderr = logs
	if err := cmd.Start(); err != nil {
		t.Fatalf("start globalping hub subprocess: %v", err)
	}
	process := &mcpProcess{cmd: cmd, done: make(chan struct{})}
	t.Cleanup(func() { process.stop(t) })
	go func() {
		process.waitErr = cmd.Wait()
		close(process.done)
	}()

	baseURL := "http://" + listenAddress
	if err := waitForMCPProcessReady(ctx, process, baseURL, token); err != nil {
		t.Fatalf("wait for globalping hub readiness: %v", err)
	}
	endpoint := baseURL + "/api/mcp"
	assertMCPProcessUnauthorized(t, endpoint, "")
	assertMCPProcessUnauthorized(t, endpoint, wrongToken)

	client := mcp.NewClient(&mcp.Implementation{Name: "mcp-process-acceptance", Version: "1.0.0"}, nil)
	session, err := client.Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: endpoint, DisableStandaloneSSE: true, MaxRetries: -1,
		HTTPClient: &http.Client{Transport: mcpProcessBearerTransport{token: token}},
	}, &mcp.ClientSessionOptions{ProtocolVersion: mcpserver.ProtocolVersion})
	if err != nil {
		t.Fatalf("connect to Hub-hosted MCP with bearer JWT: %v", err)
	}
	defer func() {
		if err := session.Close(); err != nil {
			t.Errorf("close MCP client session: %v", err)
		}
	}()
	if initialized := session.InitializeResult(); initialized == nil || initialized.ProtocolVersion != mcpserver.ProtocolVersion {
		t.Fatalf("MCP negotiated protocol = %+v, want %s", initialized, mcpserver.ProtocolVersion)
	}
	discover, err := session.Discover(ctx, &mcp.DiscoverParams{})
	if err != nil {
		t.Fatalf("MCP server/discover: %v", err)
	}
	if !slices.Equal(discover.SupportedVersions, []string{mcpserver.ProtocolVersion}) {
		t.Fatalf("MCP server/discover versions = %v, want [%s]", discover.SupportedVersions, mcpserver.ProtocolVersion)
	}

	pingResponse, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "ping", Arguments: mcpserver.PingArgs{
		Destinations: []string{"192.0.2.1"}, From: []string{"mock-source"},
		Count: 2, IntervalMS: 1, PacketTimeoutMS: 100,
	}})
	if err != nil {
		t.Fatalf("MCP Ping: %v", err)
	}
	if pingResponse == nil || pingResponse.IsError {
		t.Fatalf("MCP Ping response = %+v", pingResponse)
	}
	encoded, err := json.Marshal(pingResponse.StructuredContent)
	if err != nil {
		t.Fatalf("encode MCP Ping structured response: %v", err)
	}
	var measurement mcpserver.MeasurementResult
	if err := json.Unmarshal(encoded, &measurement); err != nil {
		t.Fatalf("decode MCP Ping structured response: %v; json = %s", err, encoded)
	}
	if measurement.Task.Kind != task.KindPing || measurement.Task.Status != task.StatusCompleted || !measurement.Terminal {
		t.Fatalf("MCP Ping Task = %+v, terminal = %v; want completed Ping", measurement.Task, measurement.Terminal)
	}

	resource, err := session.ReadResource(ctx, &mcp.ReadResourceParams{URI: mcpserver.SourcesURI})
	if err != nil {
		t.Fatalf("read MCP Sources resource: %v", err)
	}
	if len(resource.Contents) != 1 {
		t.Fatalf("MCP Sources resource contents = %+v, want one JSON document", resource.Contents)
	}
	var sources source.Page
	if err := json.Unmarshal([]byte(resource.Contents[0].Text), &sources); err != nil {
		t.Fatalf("decode MCP Sources resource: %v; text = %s", err, resource.Contents[0].Text)
	}
	if len(sources.Items) != 1 || sources.Items[0].SourceID != "mock-source" || sources.Items[0].NodeName != "mock-source" {
		t.Fatalf("MCP Sources resource = %+v, want mock-source", sources.Items)
	}
}
