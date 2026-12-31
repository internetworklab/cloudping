// Package taskclient implements the public v1 Task client used by terminal consumers.
package taskclient

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/internetworklab/cloudping/pkg/datachannel"
	"github.com/internetworklab/cloudping/pkg/source"
	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/pion/webrtc/v4"
	quicGo "github.com/quic-go/quic-go"
)

type Client struct {
	baseURL               *url.URL
	token                 string
	httpClient            *http.Client
	WebRTCAPI             *webrtc.API
	SignalingTransport    SignalingTransport
	QUICServerAddress     string
	WebSocketSignalingURL string
	InsecureSkipVerify    bool
	QUICDial              func(context.Context, string, *tls.Config) (*quicGo.Conn, error)
	SignalingTimeout      time.Duration
	TimingObserver        datachannel.TimingObserver
}

type Problem struct {
	Type     string `json:"type"`
	Title    string `json:"title"`
	Status   int    `json:"status"`
	Detail   string `json:"detail"`
	Instance string `json:"instance"`
	Code     string `json:"code"`
}

func (p *Problem) Error() string {
	if p.Code != "" {
		return fmt.Sprintf("hub returned %s (%s): %s", p.Title, p.Code, p.Detail)
	}
	return fmt.Sprintf("hub returned HTTP %d: %s", p.Status, p.Detail)
}

// ParseHubBaseURL accepts either a Hub root URL or its public /api base URL.
// The returned URL always has exactly one trailing /api path segment.
func ParseHubBaseURL(baseURL string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(baseURL))
	if err != nil || parsed == nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
		return nil, fmt.Errorf("hub URL must be an absolute http(s) URL")
	}
	if parsed.RawQuery != "" || parsed.Fragment != "" || parsed.User != nil {
		return nil, fmt.Errorf("hub URL cannot contain query, fragment or userinfo")
	}
	parsed.Path = strings.TrimRight(parsed.Path, "/")
	if !strings.HasSuffix(parsed.Path, "/api") {
		parsed.Path += "/api"
	}
	return parsed, nil
}

func New(baseURL, token string, httpClient *http.Client) (*Client, error) {
	parsed, err := ParseHubBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if httpClient == nil {
		httpClient = &http.Client{}
	}
	return &Client{baseURL: parsed, token: token, httpClient: httpClient, WebRTCAPI: webrtc.NewAPI(), SignalingTransport: SignalingTransportQUIC, SignalingTimeout: 15 * time.Second}, nil
}

func (c *Client) endpoint(path string) string {
	return c.baseURL.String() + path
}

func (c *Client) newRequest(ctx context.Context, method, path string, body io.Reader) (*http.Request, error) {
	request, err := http.NewRequestWithContext(ctx, method, c.endpoint(path), body)
	if err != nil {
		return nil, err
	}
	if c.token != "" {
		request.Header.Set("Authorization", "Bearer "+c.token)
	}
	return request, nil
}

func decodeProblem(response *http.Response) error {
	defer response.Body.Close()
	var problem Problem
	decoder := json.NewDecoder(io.LimitReader(response.Body, 1024*1024))
	if err := decoder.Decode(&problem); err != nil {
		return fmt.Errorf("hub returned HTTP %d", response.StatusCode)
	}
	if problem.Status == 0 {
		problem.Status = response.StatusCode
	}
	return &problem
}

func (c *Client) doJSON(ctx context.Context, method, path string, requestBody, responseBody any, headers map[string]string) (http.Header, error) {
	var body io.Reader
	if requestBody != nil {
		encoded, err := json.Marshal(requestBody)
		if err != nil {
			return nil, fmt.Errorf("encode hub request: %w", err)
		}
		body = bytes.NewReader(encoded)
	}
	request, err := c.newRequest(ctx, method, path, body)
	if err != nil {
		return nil, err
	}
	if requestBody != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := c.httpClient.Do(request)
	if err != nil {
		return nil, fmt.Errorf("call hub API: %w", err)
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return nil, decodeProblem(response)
	}
	defer response.Body.Close()
	if responseBody != nil {
		decoder := json.NewDecoder(io.LimitReader(response.Body, 4*1024*1024))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(responseBody); err != nil {
			return nil, fmt.Errorf("decode hub response: %w", err)
		}
	}
	return response.Header, nil
}

type createTaskRequest struct {
	Kind   task.Kind    `json:"kind"`
	Spec   task.Spec    `json:"spec"`
	Client *task.Client `json:"client"`
}

func (c *Client) CreateTask(ctx context.Context, kind task.Kind, spec task.Spec) (task.Task, error) {
	var created task.Task
	_, err := c.doJSON(ctx, http.MethodPost, "/v1/tasks", createTaskRequest{Kind: kind, Spec: spec, Client: &task.Client{Name: "cli"}}, &created, map[string]string{"Idempotency-Key": uuid.NewString()})
	return created, err
}

func (c *Client) Sources(ctx context.Context) ([]source.Info, error) {
	var page source.Page
	_, err := c.doJSON(ctx, http.MethodGet, "/v1/sources", nil, &page, nil)
	return page.Items, err
}

func (c *Client) GetTask(ctx context.Context, taskID string) (task.Task, error) {
	var stored task.Task
	_, err := c.doJSON(ctx, http.MethodGet, "/v1/tasks/"+url.PathEscape(taskID), nil, &stored, nil)
	return stored, err
}

func (c *Client) CancelTask(ctx context.Context, taskID string) error {
	var cancelled task.Task
	_, err := c.doJSON(ctx, http.MethodPost, "/v1/tasks/"+url.PathEscape(taskID)+"/cancel", nil, &cancelled, nil)
	return err
}
