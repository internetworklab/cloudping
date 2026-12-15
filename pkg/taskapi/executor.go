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
	ctx, cancel := context.WithCancel(h.ctx)
	h.executorCancels[created.TaskID] = cancel
	h.executors.Add(1)
	go h.executeTask(ctx, created)
}

func (h *Hub) executeTask(ctx context.Context, created task.Task) {
	defer h.executors.Done()
	defer func() {
		h.executorMu.Lock()
		delete(h.executorCancels, created.TaskID)
		h.executorMu.Unlock()
	}()
	err := h.config.Executor.Execute(ctx, created)
	if h.ctx.Err() != nil {
		return
	}
	if ctx.Err() != nil {
		current, getErr := h.store.GetTaskForIngestion(context.Background(), created.TaskID)
		if getErr == nil && current.Status == task.StatusCancelling {
			_, _ = task.TransitionTask(context.Background(), h.store, created.TaskID, task.StatusCancelled, nil)
			return
		}
	}
	if err == nil {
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
