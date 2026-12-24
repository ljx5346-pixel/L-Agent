// Package daemon 实现后台服务进程。
package daemon

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

const (
	startReadyTimeout = 5 * time.Second
	stopExitTimeout   = 12 * time.Second
	probeTimeout      = 500 * time.Millisecond
	pollInterval      = 100 * time.Millisecond

	runKeyPath   = `Software\Microsoft\Windows\CurrentVersion\Run`
	runValueName = "MyAgent"
)

const usage = `用法：myagent daemon [start|stop|status|install|uninstall]
  （无参数）  前台运行服务
  start       后台拉起服务，管道就绪返回 0
  stop        请求服务退出并等待其结束
  status      输出服务信息，服务未运行返回 1
  install     写入当前用户开机自启项
  uninstall   删除开机自启项`

// RunCLI 处理 daemon 子命令及其后参数，返回进程退出码。
func RunCLI(args []string) int {
	if len(args) == 0 {
		return NewDaemon().Run()
	}
	switch args[0] {
	case "start":
		return cmdStart()
	case "stop":
		return cmdStop()
	case "status":
		return cmdStatus()
	case "install":
		return cmdInstall()
	case "uninstall":
		return cmdUninstall()
	}
	fmt.Fprintf(os.Stderr, "未知子命令：%s\n%s\n", args[0], usage)
	return 1
}

// dial 以 CLI 身份连接服务，timeout 内未连上返回错误。
func dial(timeout time.Duration) (*rpc.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return rpc.Dial(ctx, "", api.ClientCLI, 0)
}

func cmdStart() int {
	if c, err := dial(probeTimeout); err == nil {
		_ = c.Close()
		fmt.Println("服务已在运行")
		return 0
	}

	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法确定可执行文件路径：", err)
		return 1
	}
	cmd := exec.Command(exe, "daemon")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.DETACHED_PROCESS | windows.CREATE_NEW_PROCESS_GROUP | windows.CREATE_NO_WINDOW,
	}
	if err := cmd.Start(); err != nil {
		fmt.Fprintln(os.Stderr, "拉起服务失败：", err)
		return 1
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
	}()

	deadline := time.Now().Add(startReadyTimeout)
	for time.Now().Before(deadline) {
		if c, err := dial(probeTimeout); err == nil {
			_ = c.Close()
			fmt.Println("服务已启动")
			return 0
		}
		select {
		case <-exited:
			// 子进程已退出：若是与另一实例竞争互斥量失败，对方可能已就绪。
			if c, err := dial(probeTimeout); err == nil {
				_ = c.Close()
				fmt.Println("服务已在运行")
				return 0
			}
			fmt.Fprintln(os.Stderr, "服务进程启动后退出，详见 logs 目录")
			return 1
		case <-time.After(pollInterval):
		}
	}
	fmt.Fprintf(os.Stderr, "服务未在 %d 秒内就绪\n", int(startReadyTimeout.Seconds()))
	return 1
}

func cmdStop() int {
	c, err := dial(2 * time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "服务未运行")
		return 1
	}
	pid := c.ServerInfo().Pid
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	_, err = rpc.Call(ctx, c, api.SystemShutdown, api.Empty{})
	cancel()
	_ = c.Close()
	if err != nil {
		fmt.Fprintln(os.Stderr, "请求关闭失败：", err)
		return 1
	}

	deadline := time.Now().Add(stopExitTimeout)
	// 管道在 store 关闭前就已不可连，先等进程本身退出，保证返回后数据已落盘。
	waitProcessExit(pid, time.Until(deadline))
	for time.Now().Before(deadline) {
		pc, err := dial(probeTimeout)
		if err != nil {
			fmt.Println("服务已停止")
			return 0
		}
		_ = pc.Close()
		time.Sleep(pollInterval)
	}
	fmt.Fprintf(os.Stderr, "服务未在 %d 秒内退出\n", int(stopExitTimeout.Seconds()))
	return 1
}

// waitProcessExit 等待进程退出；无法打开进程句柄时直接返回，由调用方继续轮询管道。
func waitProcessExit(pid int, timeout time.Duration) {
	if pid <= 0 || timeout <= 0 {
		return
	}
	h, err := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
	if err != nil {
		return
	}
	defer windows.CloseHandle(h)
	_, _ = windows.WaitForSingleObject(h, uint32(timeout.Milliseconds()))
}

func cmdStatus() int {
	c, err := dial(2 * time.Second)
	if err != nil {
		fmt.Fprintln(os.Stderr, "服务未运行")
		return 1
	}
	defer c.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	st, err := rpc.Call(ctx, c, api.SystemStatus, api.Empty{})
	if err != nil {
		fmt.Fprintln(os.Stderr, "查询状态失败：", err)
		return 1
	}
	uptime := time.Since(time.UnixMilli(st.StartedAt)).Round(time.Second)
	fmt.Printf("版本：%s\npid：%d\n运行时长：%s\n数据根目录：%s\n", st.Version, st.Pid, uptime, st.Home)
	return 0
}

func cmdInstall() int {
	exe, err := os.Executable()
	if err != nil {
		fmt.Fprintln(os.Stderr, "无法确定可执行文件路径：", err)
		return 1
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		fmt.Fprintln(os.Stderr, "打开注册表失败：", err)
		return 1
	}
	defer k.Close()
	if err := k.SetStringValue(runValueName, `"`+exe+`" daemon start`); err != nil {
		fmt.Fprintln(os.Stderr, "写入注册表失败：", err)
		return 1
	}
	fmt.Println("已写入开机自启项")
	return 0
}

func cmdUninstall() int {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			fmt.Println("开机自启项不存在")
			return 0
		}
		fmt.Fprintln(os.Stderr, "打开注册表失败：", err)
		return 1
	}
	defer k.Close()
	if err := k.DeleteValue(runValueName); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			fmt.Println("开机自启项不存在")
			return 0
		}
		fmt.Fprintln(os.Stderr, "删除注册表项失败：", err)
		return 1
	}
	fmt.Println("已删除开机自启项")
	return 0
}
