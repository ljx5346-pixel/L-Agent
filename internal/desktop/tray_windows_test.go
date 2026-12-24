package desktop

import (
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

func TestParseRunningTasks(t *testing.T) {
	tests := []struct {
		name string
		snap api.StatusSnapshotResult
		want runningTaskSummary
	}{
		{
			name: "无运行中任务",
			snap: api.StatusSnapshotResult{
				WIP: 0,
				Fields: []api.StatusField{
					{Key: "tasks", Value: "0"},
					{Key: "wip", Value: "0"},
				},
			},
			want: runningTaskSummary{Sessions: 0, Dispatches: 0},
		},
		{
			name: "仅会话任务运行中",
			snap: api.StatusSnapshotResult{
				WIP: 0,
				Fields: []api.StatusField{
					{Key: "tasks", Value: "2"},
				},
			},
			want: runningTaskSummary{Sessions: 2, Dispatches: 0},
		},
		{
			name: "仅下发任务运行中",
			snap: api.StatusSnapshotResult{
				WIP: 3,
				Fields: []api.StatusField{
					{Key: "tasks", Value: "0"},
				},
			},
			want: runningTaskSummary{Sessions: 0, Dispatches: 3},
		},
		{
			name: "会话与下发同时运行且兼容字段回退",
			snap: api.StatusSnapshotResult{
				WIP: 0,
				Fields: []api.StatusField{
					{Key: "tasks", Value: "4"},
					{Key: "wip", Value: "2"},
				},
			},
			want: runningTaskSummary{Sessions: 4, Dispatches: 2},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := parseRunningTasks(tc.snap)
			if got != tc.want {
				t.Fatalf("parseRunningTasks() = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestFormatExitConfirmMessage(t *testing.T) {
	msg := formatExitConfirmMessage(runningTaskSummary{Sessions: 2})
	if !strings.Contains(msg, "2 个任务") {
		t.Fatalf("unexpected message: %q", msg)
	}

	msg = formatExitConfirmMessage(runningTaskSummary{Sessions: 1, Dispatches: 1})
	if !strings.Contains(msg, "1 个下发任务") {
		t.Fatalf("unexpected message: %q", msg)
	}

	msg = formatExitConfirmMessage(runningTaskSummary{Sessions: 3, Dispatches: 1})
	if !strings.Contains(msg, "3 个会话任务") || !strings.Contains(msg, "1 个下发任务") {
		t.Fatalf("unexpected message: %q", msg)
	}
}

func TestTrayRequestExitNoTasks(t *testing.T) {
	closed := make(chan struct{}, 1)
	var dialogCalled atomic.Bool

	tc := &trayController{
		log: slog.New(slog.DiscardHandler),
		checkRunningTasks: func() (runningTaskSummary, error) {
			return runningTaskSummary{}, nil
		},
		confirmDialog: func(string, string) bool {
			dialogCalled.Store(true)
			return false
		},
		triggerClose: func() {
			closed <- struct{}{}
		},
	}

	tc.requestExit()

	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("期望无运行任务时直接触发关闭")
	}
	if dialogCalled.Load() {
		t.Fatal("无运行任务时不应弹出确认框")
	}
	if !tc.allowClose.Load() {
		t.Fatal("期望 allowClose 已置为 true")
	}
}

func TestTrayRequestExitWithRunningTasksCancelAndConfirm(t *testing.T) {
	t.Run("用户取消关闭", func(t *testing.T) {
		done := make(chan struct{})
		var closeTriggered atomic.Bool

		tc := &trayController{
			log: slog.New(slog.DiscardHandler),
			checkRunningTasks: func() (runningTaskSummary, error) {
				return runningTaskSummary{Sessions: 1}, nil
			},
			confirmDialog: func(title, msg string) bool {
				defer close(done)
				if title != "确认关闭" || !strings.Contains(msg, "1 个任务") {
					t.Errorf("确认框文案异常: title=%q msg=%q", title, msg)
				}
				return false
			},
			triggerClose: func() {
				closeTriggered.Store(true)
			},
		}

		tc.requestExit()
		select {
		case <-done:
		case <-time.After(time.Second):
			t.Fatal("未弹出确认框")
		}
		// 等待 goroutine 退出 defer。
		deadline := time.Now().Add(time.Second)
		for tc.confirmingExit.Load() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		if closeTriggered.Load() {
			t.Fatal("用户取消后不应触发关闭")
		}
		if tc.allowClose.Load() {
			t.Fatal("用户取消后 allowClose 应保持 false")
		}
	})

	t.Run("用户确认关闭", func(t *testing.T) {
		closed := make(chan struct{}, 1)
		tc := &trayController{
			log: slog.New(slog.DiscardHandler),
			checkRunningTasks: func() (runningTaskSummary, error) {
				return runningTaskSummary{Sessions: 2, Dispatches: 1}, nil
			},
			confirmDialog: func(string, string) bool {
				return true
			},
			triggerClose: func() {
				closed <- struct{}{}
			},
		}

		tc.requestExit()
		select {
		case <-closed:
		case <-time.After(time.Second):
			t.Fatal("用户确认后应触发关闭")
		}
		if !tc.allowClose.Load() {
			t.Fatal("用户确认后 allowClose 应为 true")
		}
	})
}

func TestTrayCopyUTF16Truncation(t *testing.T) {
	var buf [6]uint16
	copyUTF16(buf[:], "abcdefghij")
	if buf[len(buf)-1] != 0 {
		t.Fatal("截断后末尾必须保留 NUL 终止符")
	}
}
