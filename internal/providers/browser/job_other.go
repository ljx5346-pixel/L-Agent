//go:build !windows

package browser

import (
	"os/exec"
	"syscall"
)

type processJob struct {
	pgid int
}

func startBrowserProcess(cmd *exec.Cmd, _ bool) (*processJob, error) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setpgid = true
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	return &processJob{pgid: cmd.Process.Pid}, nil
}

func (j *processJob) terminate() {
	if j == nil || j.pgid <= 0 {
		return
	}
	_ = syscall.Kill(-j.pgid, syscall.SIGKILL)
}

func (j *processJob) close() {
	j.terminate()
}

func hideWindowFromTaskbar(_ int) {}
