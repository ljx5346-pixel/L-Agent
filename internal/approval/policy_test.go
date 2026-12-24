package approval

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/ljx5346-pixel/L-Agent/internal/core"
	"github.com/ljx5346-pixel/L-Agent/internal/llm"
)

func allowed(r core.HookResult) bool { return r.Decision == core.AllowResult().Decision }

func TestCheckBanned(t *testing.T) {
	for _, c := range []string{
		`ssh a@b`, `(ssh a@b)`, `{ ssh a@b }`, `if ($true) { ssh a@b }`, `timeout 5 ssh a@b`,
		`xargs ssh`, `powershell -EncodedCommand c3No`, `pwsh -enc c3No`,
		`powershell -NoProfile -com "ssh a"`, `cmd /c"ssh a"`,
	} {
		if CheckBanned(c, "") == nil {
			t.Errorf("应拦截: %s", c)
		}
	}
	for _, c := range []string{`echo "(ssh)"`, `go test ./...`, `powershell -ExecutionPolicy Bypass -File build.ps1`} {
		if v := CheckBanned(c, ""); v != nil {
			t.Errorf("不应拦截: %s (%s)", c, v.Reason)
		}
	}
	for _, c := range []string{
		`(git push)`, `git -c alias.x=push x`, `git remote set-url origin u`,
		`git branch -f main HEAD~3`, `git branch topic`, `git update-ref -d refs/heads/main`,
	} {
		if CheckBanned(c, ModeExecutor) == nil {
			t.Errorf("执行器应拦截: %s", c)
		}
	}
	for _, c := range []string{`git status`, `git remote -v`, `git branch -a`, `git worktree list`} {
		if CheckBanned(c, ModeExecutor) != nil {
			t.Errorf("执行器应放行: %s", c)
		}
	}
}

func TestAllowlistShell(t *testing.T) {
	a, err := New(Options{Policy: PolicyAllowlist, ShellPrefixes: []string{"git status", "git diff", "go test", "dir"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{`git status`, `git  status --short`, `go test ./...`, `git status; git diff`} {
		if !allowed(a.checkAllowlist(ToolShell, c)) {
			t.Errorf("应放行: %s", c)
		}
	}
	for _, c := range []string{
		`git status > x`, `git statusfoo`, `dirty.exe`, `git status (Remove-Item x)`,
		`git status @(Remove-Item x)`, `git status "$(Remove-Item x)"`, `git status; del x`,
		`go test -exec calc ./...`, `go test "--toolexec=calc" ./...`, `git diff --output=x`,
	} {
		if allowed(a.checkAllowlist(ToolShell, c)) {
			t.Errorf("应拒绝: %s", c)
		}
	}
}

func TestAlwaysMemory(t *testing.T) {
	prompts := 0
	opts := Options{Policy: PolicyAsk, Memory: NewMemory(), Prompter: PrompterFunc(func(context.Context, Request) (string, error) {
		prompts++
		return DecisionAlways, nil
	})}
	run := func(cmd string) {
		a, err := New(opts) // 每轮新建审批器，记忆应跨轮保留。
		if err != nil {
			t.Fatal(err)
		}
		if _, err := a.checkAsk(context.Background(), ToolShell, cmd, ""); err != nil {
			t.Fatal(err)
		}
	}
	run(`git status`)
	run(`git log`)
	if prompts != 1 {
		t.Fatalf("简单命令应按程序名记忆，弹窗 %d 次", prompts)
	}
	run(`git status; Remove-Item -Recurse C:\data`)
	run(`git log | iex`)
	if prompts != 3 {
		t.Fatalf("复合命令不应沿用记忆，弹窗 %d 次", prompts)
	}
}

func TestReadRoots(t *testing.T) {
	work, other := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "secret"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	a, err := New(Options{Policy: PolicyAllowlist, Tools: []string{"read"}, Roots: []string{work}})
	if err != nil {
		t.Fatal(err)
	}
	check := func(path string) bool {
		raw, _ := json.Marshal(map[string]string{"path": path})
		r, _ := a.Hook()(context.Background(), &core.HookEvent{ToolCall: llm.ToolCall{Name: "read", Arguments: string(raw)}})
		return allowed(r)
	}
	for _, p := range []string{"a.go", filepath.Join(work, "sub", "a.go")} {
		if !check(p) {
			t.Errorf("应放行: %s", p)
		}
	}
	outside := []string{filepath.Join(other, "secret"), "../x"}
	// Windows 上创建符号链接需要额外权限，失败时只跳过这一项。
	if os.Symlink(other, filepath.Join(work, "link")) == nil {
		outside = append(outside, "link/secret", "link/not-yet-created")
	}
	for _, p := range outside {
		if check(p) {
			t.Errorf("应拒绝: %s", p)
		}
	}
}
