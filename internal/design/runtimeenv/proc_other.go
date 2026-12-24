//go:build !windows

package runtimeenv

import (
	"bytes"
	"context"
	"os/exec"
)

const exeSuffix = ""

// hideWindow 在其他平台为空实现。
func hideWindow(*exec.Cmd) {}

// resolveLaunch 在其他平台直接返回原命令与参数。
func resolveLaunch(name string, args []string) (string, []string) {
	return name, args
}

// runProcess 在其他平台直接执行命令，取消时由 CommandContext 终止直接子进程。
func runProcess(ctx context.Context, name string, args []string, dir string, env []string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	if dir != "" {
		cmd.Dir = dir
	}
	if len(env) > 0 {
		cmd.Env = env
	}
	var buf bytes.Buffer
	cmd.Stdout = &buf
	cmd.Stderr = &buf
	err := cmd.Run()
	return buf.Bytes(), err
}
