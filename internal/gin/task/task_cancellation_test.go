package task

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/nichuanfang/gymdl/config"
	"github.com/nichuanfang/gymdl/processor"
	"github.com/nichuanfang/gymdl/processor/video"
)

type cancellationTestProcessor struct{ downloaded bool }

func (p *cancellationTestProcessor) Init(*config.Config)        {}
func (p *cancellationTestProcessor) Name() processor.LinkType   { return processor.LinkYoutube }
func (p *cancellationTestProcessor) Videos() []*video.VideoInfo { return nil }
func (p *cancellationTestProcessor) Download(string) error {
	p.downloaded = true
	return nil
}

func TestCancelledQueuedTaskDoesNotStartProcessor(t *testing.T) {
	manager := NewTaskManagerWithDBPath(&config.Config{}, filepath.Join(t.TempDir(), "history.sqlite"), "")
	defer manager.Close()
	if err := manager.InitializationError(); err != nil {
		t.Fatal(err)
	}
	task := &Task{ID: "cancelled", Status: TaskStatusPending, CreatedAt: time.Now(), UpdatedAt: time.Now()}
	manager.tasks[task.ID] = task
	processor := &cancellationTestProcessor{}
	if !manager.CancelTask(task.ID) {
		t.Fatal("pending task was not cancelled")
	}
	manager.runTask(task, processor, &config.Config{}, "")
	if processor.downloaded {
		t.Fatal("cancelled task started its processor")
	}
}
