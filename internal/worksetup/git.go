package worksetup

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
)

func command(ctx context.Context, dir, name string, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	return cmd
}

func (p *plan) git(args ...string) (string, error) {
	cmd := command(p.ctx, p.root, "git", append([]string{"--literal-pathspecs"}, args...)...)
	// 从终端启动的 L 可能继承其他仓库的索引和工作树。
	for _, v := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(v), "GIT_") {
			cmd.Env = append(cmd.Env, v)
		}
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w %s", args[0], err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

func (p *plan) checkGit(files []string) error {
	if !p.repo {
		return nil
	}
	for _, state := range []string{"MERGE_HEAD", "CHERRY_PICK_HEAD", "REVERT_HEAD", "rebase-merge", "rebase-apply"} {
		path, err := p.git("rev-parse", "--git-path", state)
		if err != nil {
			return err
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(p.root, path)
		}
		if exists(path) {
			return fmt.Errorf("仓库操作尚未完成，暂停自动提交：%s", state)
		}
	}
	if len(files) == 0 {
		return nil
	}
	status, err := p.git(append([]string{"status", "--porcelain", "--untracked-files=all", "--"}, files...)...)
	if err != nil {
		return err
	}
	if status != "" {
		return fmt.Errorf("初始化目标已有改动，请先处理或取消自动提交：%s", status)
	}
	return nil
}

func (p *plan) commit(files []string, model string) error {
	if len(files) == 0 {
		return nil
	}
	// 限定到实际写入的文件，保留用户已暂存的其他路径。禁止对目录整体暂存。
	if _, err := p.git(append([]string{"add", "--"}, files...)...); err != nil {
		return err
	}
	msg := "chore: 初始化项目开发底座与文档规范"
	if p.report.Mode != "init" {
		msg = "chore: 补全项目开发配置"
	}
	if model != "" {
		msg += "\n\nCo-authored-by: " + model + " <noreply@openai.com>"
	}
	out, err := p.git(append([]string{"commit", "--only", "-m", msg, "--"}, files...)...)
	if err == nil {
		p.log(strings.SplitN(out, "\n", 2)[0])
	}
	return err
}
