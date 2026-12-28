package ledger

import (
	"context"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

func TestEstimateCredits(t *testing.T) {
	cases := []struct {
		name  string
		usage llm.Usage
		want  float64
	}{
		{
			name:  "zero",
			usage: llm.Usage{},
			want:  0,
		},
		{
			name: "cached input is not double counted",
			usage: llm.Usage{
				InputTokens:     6_868_158,
				CacheReadTokens: 6_587_264,
				OutputTokens:    305_678,
			},
			// (280894*1.0 + 6587264*0.1 + 305678*2.0) / 1e6 = 1.5509764
			want: 1.5509764,
		},
		{
			name: "cache larger than input clamps uncached to zero",
			usage: llm.Usage{
				InputTokens:      100_000,
				CacheReadTokens:  500_000,
				CacheWriteTokens: 200_000,
				OutputTokens:     50_000,
			},
			// (0*1.0 + 500000*0.1 + 200000*1.25 + 50000*2.0) / 1e6 = 0.4
			want: 0.4,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := estimateCredits(tc.usage)
			if math.Abs(got-tc.want) > 1e-9 {
				t.Fatalf("estimateCredits(%+v) = %.9f, want %.9f", tc.usage, got, tc.want)
			}
		})
	}
}

// fakeCreditRepo 仅实现本测试所需的 LedgerRepo 方法，验证 EndTask 收尾对账写库不受外层短超时拖累。
type fakeCreditRepo struct {
	store.LedgerRepo

	mu         sync.Mutex
	used       float64
	expired    float64
	reconciled bool
	setCalled  bool
	setCtxErr  error
}

func (r *fakeCreditRepo) GetTaskRun(_ context.Context, _ string) (store.TaskRun, error) {
	return store.TaskRun{}, store.ErrNotFound
}

func (r *fakeCreditRepo) StartTaskRun(_ context.Context, _ store.TaskStartInput) error {
	return nil
}

func (r *fakeCreditRepo) EndTaskRun(_ context.Context, _ store.TaskEndInput) error {
	return nil
}

func (r *fakeCreditRepo) TaskRunBreakdowns(_ context.Context, _ string) ([]store.TaskRunBreakdown, error) {
	return []store.TaskRunBreakdown{
		{Provider: "workbuddy", AccountID: "acc-1", Model: "deepseek-v4.1-flash"},
	}, nil
}

func (r *fakeCreditRepo) SetTaskCredits(ctx context.Context, _ string, used, expired float64, reconciled bool) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.setCalled = true
	r.setCtxErr = ctx.Err()
	if err := ctx.Err(); err != nil {
		return err
	}
	r.used = used
	r.expired = expired
	r.reconciled = reconciled
	return nil
}

func TestEndTaskReconcileSurvivesShortCallerTimeout(t *testing.T) {
	repo := &fakeCreditRepo{}
	var (
		mu       sync.Mutex
		calls    int
		baseline = make(chan struct{})
	)
	svc, err := New(Options{
		Repo:                 repo,
		CreditSampleInterval: time.Hour,
		CreditProviders:      func(string) []string { return []string{"workbuddy"} },
		CreditSnapshot: func(_ context.Context, _ []string) (CreditSnapshot, error) {
			mu.Lock()
			calls++
			n := calls
			mu.Unlock()
			if n == 1 {
				defer close(baseline)
				return CreditSnapshot{
					"workbuddy": {{AccountID: "acc-1", Total: 100}},
				}, nil
			}
			// 模拟收尾采样耗时超过调用方 ctx 超时（20ms）。
			time.Sleep(60 * time.Millisecond)
			return CreditSnapshot{
				"workbuddy": {{AccountID: "acc-1", Total: 96.5}},
			}, nil
		},
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}

	if err := svc.StartTask(context.Background(), TaskStart{TaskID: "task-1", Title: "test"}); err != nil {
		t.Fatalf("StartTask() error = %v", err)
	}
	select {
	case <-baseline:
	case <-time.After(time.Second):
		t.Fatal("baseline snapshot did not complete")
	}

	shortCtx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := svc.EndTask(shortCtx, TaskEnd{TaskID: "task-1", Status: TaskStatusDone, WorkMs: 1000}); err != nil {
		t.Fatalf("EndTask() error = %v", err)
	}

	repo.mu.Lock()
	defer repo.mu.Unlock()
	if !repo.setCalled {
		t.Fatal("expected SetTaskCredits to be called")
	}
	if repo.setCtxErr != nil {
		t.Fatalf("SetTaskCredits received cancelled ctx: %v", repo.setCtxErr)
	}
	if !repo.reconciled || math.Abs(repo.used-3.5) > 1e-6 {
		t.Fatalf("got reconciled=%v used=%v, want true and 3.5", repo.reconciled, repo.used)
	}
}
