package taskapi

import (
	"context"

	"github.com/internetworklab/cloudping/pkg/task"
)

func (h *Hub) startExecutor(created task.Task) {
	h.executorMu.Lock()
	defer h.executorMu.Unlock()
	if h.executorClosing {
		return
	}
	h.executors.Add(1)
	go h.executeTask(created)
}

func (h *Hub) executeTask(created task.Task) {
	defer h.executors.Done()
	err := h.config.Executor.Execute(h.ctx, created)
	if err == nil || h.ctx.Err() != nil {
		return
	}
	current, getErr := h.store.GetTaskForIngestion(context.Background(), created.TaskID)
	if getErr != nil || current.Status.Terminal() {
		return
	}
	reason := &task.Error{
		Code: "executor_failed", Message: "the task executor stopped before completion",
		Source: "hub", Attribution: "platform", Confidence: "confirmed", Stage: "internal",
		Scope: "task", Terminal: true, RetryHint: "unknown",
	}
	_, _ = task.TransitionTask(context.Background(), h.store, created.TaskID, task.StatusFailed, reason)
}
