package task_test

import (
	"testing"

	"github.com/internetworklab/cloudping/pkg/task"
	"github.com/internetworklab/cloudping/pkg/task/tasktest"
)

func TestMemoryStoreContract(t *testing.T) {
	tasktest.RunStoreContract(t, func(t *testing.T) task.Store {
		return task.NewMemoryStore()
	})
}
