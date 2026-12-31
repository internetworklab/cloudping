package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/taskapi"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func resourceResult(uri string, value any) (*mcp.ReadResourceResult, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	return &mcp.ReadResourceResult{Contents: []*mcp.ResourceContents{{
		URI: uri, MIMEType: "application/json", Text: string(data),
	}}}, nil
}

func (s *server) readSources(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	page, err := s.tasks.ListSources(ctx)
	if err != nil {
		return nil, err
	}
	return resourceResult(req.Params.URI, page)
}

func (s *server) readIPInfoProviders(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	if _, err := taskapi.OwnerFromContext(ctx); err != nil {
		return nil, err
	}
	providers, err := s.providerNames(nil)
	if err != nil {
		providers = []string{}
	}
	return resourceResult(req.Params.URI, map[string]any{"items": providers})
}

func (s *server) readTask(ctx context.Context, req *mcp.ReadResourceRequest) (*mcp.ReadResourceResult, error) {
	uri := req.Params.URI
	parsed, err := url.Parse(uri)
	if err != nil || parsed.Scheme != "cloudping" || parsed.Host != "tasks" {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	taskID := strings.TrimPrefix(parsed.Path, "/")
	if taskID == "" || strings.Contains(taskID, "/") {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	var after int64
	if value := parsed.Query().Get("after_stream_seq"); value != "" {
		after, err = strconv.ParseInt(value, 10, 64)
		if err != nil || after < 0 {
			return nil, fmt.Errorf("after_stream_seq must be a non-negative integer")
		}
	}
	limit := 0
	if value := parsed.Query().Get("limit"); value != "" {
		limit, err = strconv.Atoi(value)
		if err != nil {
			return nil, fmt.Errorf("limit must be an integer")
		}
	}
	result, err := s.readMeasurement(ctx, taskID, after, limit)
	if errors.Is(err, task.ErrNotFound) {
		return nil, mcp.ResourceNotFoundError(uri)
	}
	if err != nil {
		return nil, err
	}
	return resourceResult(uri, result)
}
