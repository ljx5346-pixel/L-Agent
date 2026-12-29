package desktop

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
	"github.com/ljx5346-pixel/L-Agent/internal/rpc"
)

const (
	wmNull              = 0x0000
	wmClose             = 0x0010
	wmContextMenu       = 0x007B
	wmLButtonUp         = 0x0202
	wmLButtonDblClk     = 0x0203
	wmRButtonUp         = 0x0205
	wmApp               = 0x8000
	wmTrayIcon          = wmApp + 1
	wmTrayExitConfirmed = wmApp + 2

	trayIconID = 1

	nimAdd    = 0x00000000
	nimModify = 0x00000001
	nimDelete = 0x00000002

	nifMessage = 0x00000001
	nifIcon    = 0x00000002
	nifTip     = 0x00000004

	mfString    = 0x0000
	mfSeparator = 0x0800

	tpmRightButton = 0x0002
	tpmNonotify    = 0x0080
	tpmReturnCmd   = 0x0100

	cmdTrayShow = 1001
	cmdTrayExit = 1002

	mbYesNo         = 0x00000004
	mbIconWarning   = 0x00000030
	mbDefButton2    = 0x00000100
	mbSetForeground = 0x00010000
	mbTopmost       = 0x00040000
	idYes           = 6

	smCxSmIcon = 49

	exitCheckTimeout = 1500 * time.Millisecond
)

var (
	shell32TrayDLL       = windows.NewLazySystemDLL("shell32.dll")
	procShellNotifyIconW = shell32TrayDLL.NewProc("Shell_NotifyIconW")

	user32TrayDLL              = windows.NewLazySystemDLL("user32.dll")
	procRegisterWindowMessageW = user32TrayDLL.NewProc("RegisterWindowMessageW")
	procShowWindow             = user32TrayDLL.NewProc("ShowWindow")
	procIsIconic               = user32TrayDLL.NewProc("IsIconic")
	procSetForegroundWindow    = user32TrayDLL.NewProc("SetForegroundWindow")
	procDestroyWindow          = user32TrayDLL.NewProc("DestroyWindow")
	procCreatePopupMenu        = user32TrayDLL.NewProc("CreatePopupMenu")
	procAppendMenuW            = user32TrayDLL.NewProc("AppendMenuW")
	procSetMenuDefaultItem     = user32TrayDLL.NewProc("SetMenuDefaultItem")
	procTrackPopupMenu         = user32TrayDLL.NewProc("TrackPopupMenu")
	procDestroyMenu            = user32TrayDLL.NewProc("DestroyMenu")
	procGetCursorPos           = user32TrayDLL.NewProc("GetCursorPos")
	procMessageBoxW            = user32TrayDLL.NewProc("MessageBoxW")
	procGetSystemMetrics       = user32TrayDLL.NewProc("GetSystemMetrics")
)

type trayGUID struct {
	Data1 uint32
	Data2 uint16
	Data3 uint16
	Data4 [8]byte
}

type notifyIconData struct {
	CbSize           uint32
	HWnd             uintptr
	UID              uint32
	UFlags           uint32
	UCallbackMessage uint32
	HIcon            uintptr
	SzTip            [128]uint16
	DwState          uint32
	DwStateMask      uint32
	SzInfo           [256]uint16
	UTimeoutOrVer    uint32
	SzInfoTitle      [64]uint16
	DwInfoFlags      uint32
	GuidItem         trayGUID
	HBalloonIcon     uintptr
}

type runningTaskSummary struct {
	Sessions   int
	Dispatches int
}

func (s runningTaskSummary) hasRunning() bool {
	return s.Sessions > 0 || s.Dispatches > 0
}

func parseRunningTasks(snap api.StatusSnapshotResult) runningTaskSummary {
	summary := runningTaskSummary{
		Dispatches: snap.WIP,
	}
	for _, f := range snap.Fields {
		switch f.Key {
		case "tasks":
			if n, err := strconv.Atoi(strings.TrimSpace(f.Value)); err == nil && n > 0 {
				summary.Sessions = n
			}
		case "wip":
			if summary.Dispatches == 0 {
				if n, err := strconv.Atoi(strings.TrimSpace(f.Value)); err == nil && n > 0 {
					summary.Dispatches = n
				}
			}
		}
	}
	return summary
}

func formatExitConfirmMessage(summary runningTaskSummary) string {
	switch {
	case summary.Dispatches > 0 && summary.Sessions > summary.Dispatches:
		return fmt.Sprintf("当前有 %d 个会话任务（含 %d 个下发任务）正在执行，关闭程序将中断这些任务。\n\n确定要关闭程序吗？", summary.Sessions, summary.Dispatches)
	case summary.Dispatches > 0:
		return fmt.Sprintf("当前有 %d 个下发任务正在执行，关闭程序将中断这些任务。\n\n确定要关闭程序吗？", summary.Dispatches)
	default:
		return fmt.Sprintf("当前有 %d 个任务正在执行，关闭程序将中断这些任务。\n\n确定要关闭程序吗？", summary.Sessions)
	}
}

var (
	trayRegistryMu sync.RWMutex
	trayRegistry   = make(map[uintptr]*trayController)
)

func registerTray(hwnd uintptr, tc *trayController) {
	trayRegistryMu.Lock()
	trayRegistry[hwnd] = tc
	trayRegistryMu.Unlock()
}

func unregisterTray(hwnd uintptr) {
	trayRegistryMu.Lock()
	delete(trayRegistry, hwnd)
	trayRegistryMu.Unlock()
}

func lookupTray(hwnd uintptr) *trayController {
	trayRegistryMu.RLock()
	tc := trayRegistry[hwnd]
	trayRegistryMu.RUnlock()
	return tc
}

// trayController 管理桌面窗口的系统托盘图标、关闭拦截（隐藏到托盘）与右键退出确认。
type trayController struct {
	hwnd              uintptr
	hIcon             uintptr
	taskbarCreatedMsg uint32
	log               *slog.Logger

	mu      sync.Mutex
	tip     string
	added   bool
	removed bool

	allowClose     atomic.Bool
	confirmingExit atomic.Bool

	checkRunningTasks func() (runningTaskSummary, error)
	confirmDialog     func(title, message string) bool
	triggerClose      func()
}

func installTray(hwnd uintptr, title string, conn *connManager, log *slog.Logger) (*trayController, error) {
	if hwnd == 0 {
		return nil, fmt.Errorf("desktop: 无效窗口句柄")
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = defaultWindowTitle
	}

	var taskbarMsg uint32
	if namePtr, err := windows.UTF16PtrFromString("TaskbarCreated"); err == nil {
		if r, _, _ := procRegisterWindowMessageW.Call(uintptr(unsafe.Pointer(namePtr))); r != 0 {
			taskbarMsg = uint32(r)
		}
	}

	tc := &trayController{
		hwnd:              hwnd,
		hIcon:             createTrayHIcon(),
		taskbarCreatedMsg: taskbarMsg,
		log:               log,
		tip:               title,
		checkRunningTasks: func() (runningTaskSummary, error) {
			return queryRunningTasks(conn)
		},
		confirmDialog: showExitConfirmDialog,
	}
	tc.triggerClose = func() {
		postFrameMessage.Call(tc.hwnd, wmTrayExitConfirmed, 0, 0)
	}

	registerTray(hwnd, tc)
	if err := tc.addIcon(); err != nil {
		unregisterTray(hwnd)
		tc.destroyIcon()
		return nil, err
	}
	return tc, nil
}

func createTrayHIcon() uintptr {
	entries := parseICOEntries(appIconICO)
	if len(entries) == 0 {
		return 0
	}
	size := 32
	if sysSize, _, _ := procGetSystemMetrics.Call(smCxSmIcon); sysSize > 0 {
		size = int(sysSize)
	}
	return createHIconFromPNG(pickICOData(entries, size), size)
}

func (tc *trayController) destroyIcon() {
	if tc.hIcon != 0 {
		procDestroyIcon.Call(tc.hIcon)
		tc.hIcon = 0
	}
}

func (tc *trayController) buildNID(flags uint32, tip string) notifyIconData {
	nid := notifyIconData{
		HWnd:             tc.hwnd,
		UID:              trayIconID,
		UFlags:           flags,
		UCallbackMessage: wmTrayIcon,
		HIcon:            tc.hIcon,
	}
	nid.CbSize = uint32(unsafe.Sizeof(nid))
	if flags&nifTip != 0 {
		copyUTF16(nid.SzTip[:], tip)
	}
	return nid
}

func copyUTF16(dst []uint16, src string) {
	if len(dst) == 0 {
		return
	}
	u16, err := windows.UTF16FromString(src)
	if err != nil {
		dst[0] = 0
		return
	}
	if len(u16) > len(dst) {
		copy(dst[:len(dst)-1], u16[:len(dst)-1])
		dst[len(dst)-1] = 0
		return
	}
	copy(dst, u16)
}

func (tc *trayController) addIcon() error {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.removed {
		return nil
	}
	flags := uint32(nifMessage | nifTip)
	if tc.hIcon != 0 {
		flags |= nifIcon
	}
	nid := tc.buildNID(flags, tc.tip)
	ok, _, err := procShellNotifyIconW.Call(nimAdd, uintptr(unsafe.Pointer(&nid)))
	if ok == 0 {
		return fmt.Errorf("desktop: 注册系统托盘图标失败: %w", err)
	}
	tc.added = true
	return nil
}

// UpdateTooltip 更新托盘图标悬停提示文本。
func (tc *trayController) UpdateTooltip(title string) {
	if tc == nil {
		return
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = defaultWindowTitle
	}
	tc.mu.Lock()
	defer tc.mu.Unlock()
	tc.tip = title
	if !tc.added || tc.removed {
		return
	}
	nid := tc.buildNID(nifTip, tc.tip)
	procShellNotifyIconW.Call(nimModify, uintptr(unsafe.Pointer(&nid)))
}

func (tc *trayController) removeIcon() {
	tc.mu.Lock()
	defer tc.mu.Unlock()
	if tc.removed {
		return
	}
	tc.removed = true
	if !tc.added {
		return
	}
	nid := tc.buildNID(0, "")
	procShellNotifyIconW.Call(nimDelete, uintptr(unsafe.Pointer(&nid)))
	tc.added = false
}

// Close 移除托盘图标并释放图标句柄，可重复调用。
func (tc *trayController) Close() {
	if tc == nil {
		return
	}
	tc.removeIcon()
	unregisterTray(tc.hwnd)
	tc.destroyIcon()
}

func (tc *trayController) hideWindow() {
	procShowWindow.Call(tc.hwnd, windows.SW_HIDE)
}

func (tc *trayController) showWindow() {
	iconic, _, _ := procIsIconic.Call(tc.hwnd)
	if iconic != 0 {
		procShowWindow.Call(tc.hwnd, windows.SW_RESTORE)
	} else {
		procShowWindow.Call(tc.hwnd, windows.SW_SHOW)
	}
	procSetForegroundWindow.Call(tc.hwnd)
}

func (tc *trayController) showContextMenu() {
	hMenu, _, _ := procCreatePopupMenu.Call()
	if hMenu == 0 {
		return
	}
	defer procDestroyMenu.Call(hMenu)

	showText, _ := windows.UTF16PtrFromString("显示窗口")
	exitText, _ := windows.UTF16PtrFromString("关闭程序")
	procAppendMenuW.Call(hMenu, mfString, cmdTrayShow, uintptr(unsafe.Pointer(showText)))
	procAppendMenuW.Call(hMenu, mfSeparator, 0, 0)
	procAppendMenuW.Call(hMenu, mfString, cmdTrayExit, uintptr(unsafe.Pointer(exitText)))
	procSetMenuDefaultItem.Call(hMenu, cmdTrayShow, 0)

	var pt struct{ X, Y int32 }
	procGetCursorPos.Call(uintptr(unsafe.Pointer(&pt)))

	// 弹出托盘菜单前必须先把所属窗口置为前景，并在菜单结束后发送 WM_NULL，
	// 否则点击桌面其他位置时菜单不会自动收起。
	procSetForegroundWindow.Call(tc.hwnd)
	cmd, _, _ := procTrackPopupMenu.Call(
		hMenu,
		tpmRightButton|tpmReturnCmd|tpmNonotify,
		uintptr(pt.X),
		uintptr(pt.Y),
		0,
		tc.hwnd,
		0,
	)
	postFrameMessage.Call(tc.hwnd, wmNull, 0, 0)

	switch cmd {
	case cmdTrayShow:
		tc.showWindow()
	case cmdTrayExit:
		tc.requestExit()
	}
}

func (tc *trayController) requestExit() {
	if !tc.confirmingExit.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer tc.confirmingExit.Store(false)

		summary, err := tc.checkRunningTasks()
		if err != nil {
			tc.log.Warn("关闭前检查运行中任务失败，按无任务处理", "err", err.Error())
		}
		if summary.hasRunning() {
			msg := formatExitConfirmMessage(summary)
			if !tc.confirmDialog("确认关闭", msg) {
				return
			}
		}

		tc.allowClose.Store(true)
		if tc.triggerClose != nil {
			tc.triggerClose()
		}
	}()
}

// handleMessage 在窗口子类化过程中拦截关闭、托盘交互与任务栏重建消息。
func (tc *trayController) handleMessage(hwnd, msg, _, lParam uintptr) (handled bool, result uintptr) {
	switch msg {
	case wmClose:
		if !tc.allowClose.Load() {
			tc.hideWindow()
			return true, 0
		}
		tc.removeIcon()
		return false, 0
	case wmTrayExitConfirmed:
		tc.allowClose.Store(true)
		tc.removeIcon()
		procDestroyWindow.Call(hwnd)
		return true, 0
	case wmTrayIcon:
		switch lParam & 0xFFFF {
		case wmLButtonUp, wmLButtonDblClk:
			tc.showWindow()
		case wmRButtonUp, wmContextMenu:
			tc.showContextMenu()
		}
		return true, 0
	case 0x0082: // WM_NCDESTROY
		tc.removeIcon()
		unregisterTray(hwnd)
		return false, 0
	}
	if tc.taskbarCreatedMsg != 0 && msg == uintptr(tc.taskbarCreatedMsg) {
		if err := tc.addIcon(); err != nil {
			tc.log.Warn("任务栏重建后恢复托盘图标失败", "err", err.Error())
		}
		return true, 0
	}
	return false, 0
}

func queryRunningTasks(conn *connManager) (runningTaskSummary, error) {
	if conn == nil {
		return runningTaskSummary{}, nil
	}
	c := conn.Client()
	if c == nil {
		return runningTaskSummary{}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), exitCheckTimeout)
	defer cancel()
	tasks, err := rpc.Call(ctx, c, api.WindowExitTasks, api.Empty{})
	if err == nil {
		return runningTaskSummary{Sessions: tasks.Sessions, Dispatches: tasks.Dispatches}, nil
	}
	// 新窗口可能复用尚未升级的常驻服务，旧服务只能提供全局快照。
	var rpcErr *rpc.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != api.ErrMethodNotFound {
		return runningTaskSummary{}, err
	}
	snap, err := rpc.Call(ctx, c, api.StatusSnapshot, api.Empty{})
	if err != nil {
		return runningTaskSummary{}, err
	}
	return parseRunningTasks(snap), nil
}

func showExitConfirmDialog(title, message string) bool {
	titlePtr, err := windows.UTF16PtrFromString(title)
	if err != nil {
		return false
	}
	msgPtr, err := windows.UTF16PtrFromString(message)
	if err != nil {
		return false
	}
	ret, _, _ := procMessageBoxW.Call(
		0,
		uintptr(unsafe.Pointer(msgPtr)),
		uintptr(unsafe.Pointer(titlePtr)),
		mbYesNo|mbIconWarning|mbDefButton2|mbSetForeground|mbTopmost,
	)
	return ret == idYes
}
