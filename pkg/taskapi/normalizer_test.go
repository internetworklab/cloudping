package taskapi

import (
	"context"
	"testing"

	"github.com/internetworklab/cloudping/pkg/task"
)

type normalizeOnlyExecutor struct{}

func (normalizeOnlyExecutor) Execute(ctx context.Context, created task.Task) error { return nil }
func (normalizeOnlyExecutor) NormalizeSpec(ctx context.Context, kind task.Kind, spec task.Spec) (task.Spec, error) {
	spec.Count = 7
	return spec, nil
}

func TestExecutorSpecNormalizerRunsBeforeImmutablePlan(t *testing.T) {
	server, _ := testHTTPHubWithConfig(t, Config{Executor: normalizeOnlyExecutor{}})
	response, created := doCreateHTTP(t, server, "owner", "normalize", createHTTPRequestBody())
	if response.StatusCode != 201 || created.Plan.Effective.Count != 7 || created.Spec.Count != 7 {
		t.Fatalf("normalized create status=%d spec=%d effective=%d", response.StatusCode, created.Spec.Count, created.Plan.Effective.Count)
	}
}
