package desktop

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jchv/go-webview2"
	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/logx"
	"github.com/ljx5346-pixel/L-Agent/internal/paths"
)

const (
	defaultWindowTitle  = "L"
	defaultWindowWidth  = 1280
	defaultWindowHeight = 820
	minWindowWidth      = 960
	minWindowHeight     = 640
)

// Options 是桌面客户端启动参数。
type Options struct {
	// InitialPath 为空时进入工作目录选择。
	InitialPath string
	// Gallery 为 true 时直接打开组件样例页。
	Gallery bool
	// DevURL 非空时加载该前端开发服务器地址，并通过 query 参数传递 bridge 与 token。
	DevURL string
}

// Run 启动本地桥接服务与原生 Edge WebView2 桌面窗口，窗口关闭时优雅退出。
func Run(opts Options) error {
	enablePerMonitorDPI()

	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	log, logCloser, err := logx.New(logx.Options{
		Dir:     paths.LogsDir(),
		Prefix:  "desktop",
		WithPID: true,
	})
	if err != nil {
		return fmt.Errorf("desktop: init logger: %w", err)
	}
	defer logCloser.Close()
	// 先登记退出信号，让看门狗覆盖后续注册的托盘、桥接服务和命名管道清理。
	exitDone := make(chan struct{})
	defer close(exitDone)
	log = log.With("component", "desktop", "pid", os.Getpid())

	initialPath := strings.TrimSpace(opts.InitialPath)
	if initialPath != "" {
		if abs, absErr := filepath.Abs(initialPath); absErr == nil {
			initialPath = abs
		}
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	conn := newConnManager(log)
	br, err := newBridge(bridgeConfig{
		initialPath: initialPath,
		gallery:     opts.Gallery,
		devURL:      opts.DevURL,
		conn:        conn,
		log:         log,
	})
	if err != nil {
		return err
	}
	conn.SetEventHandler(br.Broadcast)
	dataPath := filepath.Join(paths.Home(), "webview2")
	popouts := newPopoutManager(popoutConfig{
		bridge:    br,
		debug:     strings.TrimSpace(opts.DevURL) != "",
		dataPath:  dataPath,
		devURL:    opts.DevURL,
		bridgeURL: br.URL(),
		token:     br.Token(),
		log:       log,
	})
	br.popouts = popouts

	targetURL, err := buildTargetURL(br.URL(), br.Token(), opts.DevURL)
	if err != nil {
		br.Close()
		return err
	}

	if !opts.Gallery {
		conn.Start(ctx)
	}
	br.Start()
	defer func() {
		popouts.closeAllOnUIThread("host_exit")
		cancel()
		br.Close()
		conn.Close()
	}()

	// 启动时单目录互斥：命中已被其他在线窗口打开的目录时，daemon 已向对方广播 window.focus，
	// 本进程记录日志后直接退出，不再创建重复窗口。
	if !opts.Gallery && initialPath != "" {
		conflict, claimErr := br.claimInitialWorkspace(ctx, initialPath)
		if claimErr != nil {
			log.Warn("启动时申领工作目录失败，继续创建窗口", "workspace", initialPath, "err", claimErr.Error())
		} else if conflict {
			log.Info("工作目录已在另一个窗口打开，已激活该窗口并退出", "workspace", initialPath)
			return nil
		}
	}
	// 重连成功后重申领本窗当前工作区，避免 daemon 重启或断线重连后丢失目录登记；
	// 首次连接的申领由上面的启动互斥分支完成。
	conn.SetReadyHandler(br.reclaimWorkspaceOnReconnect)

	log.Info("启动桌面窗口", "bridge", br.URL(), "dev_url", opts.DevURL, "gallery", opts.Gallery)

	w := webview2.NewWithOptions(webview2.WebViewOptions{
		Debug:     strings.TrimSpace(opts.DevURL) != "",
		AutoFocus: true,
		DataPath:  dataPath,
		WindowOptions: webview2.WindowOptions{
			Title:  defaultWindowTitle,
			Width:  defaultWindowWidth,
			Height: defaultWindowHeight,
		},
	})
	if w == nil {
		return errors.New("desktop: 创建 WebView2 窗口失败，请确认系统已安装 Microsoft Edge WebView2 Runtime")
	}

	var closed atomic.Bool

	w.SetSize(defaultWindowWidth, defaultWindowHeight, webview2.HintNone)
	w.SetSize(minWindowWidth, minWindowHeight, webview2.HintMin)
	// 先设置还原尺寸和最小尺寸，避免 SetSize 覆盖最大化后的窗口边界。
	hwnd := uintptr(w.Window())
	if err := hideCaption(hwnd); err != nil {
		log.Warn("设置自定义标题栏失败", "error", err)
	}
	registerMainFrame(hwnd, br, popouts)
	defer unregisterMainFrame(hwnd)
	tray, err := installTray(hwnd, defaultWindowTitle, conn, log)
	if err != nil {
		log.Warn("初始化系统托盘失败", "error", err)
	}
	defer tray.Close()
	br.SetTitleHandler(func(title string) {
		if closed.Load() {
			return
		}
		w.Dispatch(func() {
			if closed.Load() {
				return
			}
			w.SetTitle(title)
			tray.UpdateTooltip(title)
		})
	})
	br.moveWindow = func() {
		w.Dispatch(func() {
			if !closed.Load() {
				dragWindow(hwnd)
			}
		})
	}
	// window.focus 置顶主窗与切换目录后优雅关闭本窗都在 UI 线程执行，并检查退出竞态。
	br.focusWindow = func() {
		w.Dispatch(func() {
			if !closed.Load() {
				focusWindow(hwnd)
			}
		})
	}
	br.closeWindow = func() {
		w.Dispatch(func() {
			if !closed.Load() {
				closeWindow(hwnd)
			}
		})
	}
	br.owner.Store(hwnd)
	cleanupIcon := applyWindowIcon(uintptr(w.Window()))
	defer cleanupIcon()
	windows.NewLazySystemDLL("user32.dll").NewProc("ShowWindow").Call(uintptr(w.Window()), windows.SW_MAXIMIZE)
	w.Navigate(targetURL)
	w.Run()

	// 退出看门狗：若 WebView2 销毁或后台资源清理发生死锁，超时后强制结束进程，避免幽灵残留。
	go func() {
		select {
		case <-exitDone:
		case <-time.After(5 * time.Second):
			log.Warn("桌面进程退出清理超时，强制终止避免残留")
			os.Exit(0)
		}
	}()

	popouts.closeAllOnUIThread("host_exit")
	br.owner.Store(0)
	closed.Store(true)
	w.Destroy()
	return nil
}

// buildTargetURL 计算 WebView2 首次导航地址：
// 生产模式加载本地 bridge 首页并附带 token；开发模式加载 DevURL 并通过 query 参数注入 bridge 基址与 token。
func buildTargetURL(bridgeURL, token, devURL string) (string, error) {
	devURL = strings.TrimSpace(devURL)
	if devURL == "" {
		u, err := url.Parse(bridgeURL + "/")
		if err != nil {
			return "", err
		}
		q := u.Query()
		q.Set("token", token)
		u.RawQuery = q.Encode()
		return u.String(), nil
	}

	u, err := url.Parse(devURL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return "", fmt.Errorf("desktop: invalid dev-url %q", devURL)
	}
	q := u.Query()
	q.Set("bridge", bridgeURL)
	q.Set("token", token)
	u.RawQuery = q.Encode()
	return u.String(), nil
}
