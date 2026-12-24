package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/executor"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
	"github.com/ljx5346-pixel/L-Agent/internal/session"
	"github.com/ljx5346-pixel/L-Agent/internal/store"
)

type stubLLMClient struct{}

func (stubLLMClient) Stream(context.Context, llm.ChatRequest) (llm.Stream, error) {
	return nil, context.Canceled
}

func TestSetReasoningToolUpdatesRunnerEffort(t *testing.T) {
	log, err := session.CreateInDir(t.TempDir(), "test-reasoning", session.SessionMeta{})
	if err != nil {
		t.Fatalf("打开测试日志失败: %v", err)
	}
	runner, err := core.NewRunner(core.RunnerConfig{
		Log:             log,
		Client:          stubLLMClient{},
		Model:           "aggregate/deepseek-v4-1-flash",
		ReasoningEffort: "low",
	})
	if err != nil {
		t.Fatalf("创建 Runner 失败: %v", err)
	}
	run := &sessionRun{runner: runner}
	tool := &setReasoningTool{run: run}

	if !isDeepSeekModelName("aggregate/deepseek-v4-1-flash") {
		t.Fatalf("应识别 DeepSeek 模型名")
	}
	if isDeepSeekModelName("aggregate/glm-5-4") {
		t.Fatalf("不应把非 DeepSeek 模型识别为 DeepSeek")
	}

	raw, _ := json.Marshal(map[string]string{"level": "high"})
	out, err := tool.Execute(context.Background(), raw)
	if err != nil {
		t.Fatalf("切换为 high 失败: %v", err)
	}
	if out == "" || runner.ReasoningEffort() != "high" {
		t.Fatalf("期望思考强度为 high，实际=%q, out=%q", runner.ReasoningEffort(), out)
	}

	raw, _ = json.Marshal(map[string]string{"level": "none"})
	if _, err := tool.Execute(context.Background(), raw); err != nil {
		t.Fatalf("切换为 none 失败: %v", err)
	}
	if runner.ReasoningEffort() != "none" {
		t.Fatalf("期望思考强度为 none，实际=%q", runner.ReasoningEffort())
	}

	raw, _ = json.Marshal(map[string]string{"level": "ultra"})
	if _, err := tool.Execute(context.Background(), raw); err == nil {
		t.Fatalf("非法档位应返回错误")
	}
}

func TestProbeSingleTaskExternalCPUAndOrphaned(t *testing.T) {
	svc := &dispatchService{
		runs: make(map[string]*dispatchRun),
	}

	// 1. 数据库显示 running 但内存中无句柄 -> orphaned
	orphaned := svc.probeSingleTask(context.Background(), api.TaskRecord{
		RunID:  "run-missing",
		Status: store.DispatchStatusRunning,
	}, 5*time.Minute)
	if orphaned.State != api.TaskHealthOrphaned {
		t.Fatalf("期望 orphaned，实际=%q", orphaned.State)
	}

	// 2. 外部执行器静默满 5 分钟，但 CPU 活跃 -> 判定 active 并推迟下一次复核
	run := &dispatchRun{
		runID:          "run-ext",
		startedAt:      time.Now().Add(-6 * time.Minute),
		lastActivityAt: time.Now().Add(-6 * time.Minute),
		externalProbe: func(context.Context) executor.ProcessProbeResult {
			return executor.ProcessProbeResult{Alive: true, ActiveProcesses: 2, CPUActive: true, Detail: "编译中"}
		},
	}
	svc.runs[run.runID] = run

	activeHealth := svc.probeSingleTask(context.Background(), api.TaskRecord{
		RunID:  run.runID,
		Status: store.DispatchStatusRunning,
	}, 5*time.Minute)
	if activeHealth.State != api.TaskHealthActive {
		t.Fatalf("CPU 活跃时期望 active，实际=%q (%s)", activeHealth.State, activeHealth.Detail)
	}
	if activeHealth.CPUActive == nil || !*activeHealth.CPUActive {
		t.Fatalf("CPUActive 应为 true")
	}

	// 3. 到达下一次复核窗口且 CPU 不活跃 -> 判定 stalled
	run.deferNextProbe(time.Now().Add(-time.Second))
	run.setExternalProbe(func(context.Context) executor.ProcessProbeResult {
		return executor.ProcessProbeResult{Alive: true, ActiveProcesses: 1, CPUActive: false, Detail: "0 jiffies"}
	})
	stalledHealth := svc.probeSingleTask(context.Background(), api.TaskRecord{
		RunID:  run.runID,
		Status: store.DispatchStatusRunning,
	}, 5*time.Minute)
	if stalledHealth.State != api.TaskHealthStalled {
		t.Fatalf("CPU 静默时期望 stalled，实际=%q (%s)", stalledHealth.State, stalledHealth.Detail)
	}
}
