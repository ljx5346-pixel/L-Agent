package desktop

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	wmDestroy       = 0x0002
	wmMove          = 0x0003
	wmSize          = 0x0005
	wmActivate      = 0x0006
	wmGetMinMaxInfo = 0x0024
	wmDisplayChange = 0x007E
	wmNCDestroy     = 0x0082
	wmNCCalcSize    = 0x0083
	wmNcLButtonDown = 0x00A1
	wmSysCommand    = 0x0112
	wmExitSizeMove  = 0x0232
	wmDPIChanged    = 0x02E0

	wmPopoutDispatch = wmApp + 10

	scMinimize = 0xF020
	scMaximize = 0xF030
	scRestore  = 0xF120
	scClose    = 0xF060
)

var (
	frameDLL                 = windows.NewLazySystemDLL("user32.dll")
	postFrameMessage         = frameDLL.NewProc("PostMessageW")
	isZoomed                 = frameDLL.NewProc("IsZoomed")
	bringWindowToTop         = frameDLL.NewProc("BringWindowToTop")
	getWindowThreadProcessId = frameDLL.NewProc("GetWindowThreadProcessId")
	attachThreadInput        = frameDLL.NewProc("AttachThreadInput")
	frameKernelDLL           = windows.NewLazySystemDLL("kernel32.dll")
	getCurrentThreadId       = frameKernelDLL.NewProc("GetCurrentThreadId")
	commonControls           = windows.NewLazySystemDLL("comctl32.dll")
	setFrameSubclass         = commonControls.NewProc("SetWindowSubclass")
	defFrameSubclass         = commonControls.NewProc("DefSubclassProc")
	removeSubclass           = commonControls.NewProc("RemoveWindowSubclass")
	frameSubclass            = windows.NewCallback(customFrameProc)
)

type minMaxInfo struct {
	PtReserved     winPoint
	PtMaxSize      winPoint
	PtMaxPosition  winPoint
	PtMinTrackSize winPoint
	PtMaxTrackSize winPoint
}

type mainFrameState struct {
	mu         sync.Mutex
	hwnd       uintptr
	lastNormal WindowRect
	bridge     *bridge
	popouts    *popoutManager
}

var (
	mainFrameMu sync.RWMutex
	mainFrames  = make(map[uintptr]*mainFrameState)
)

func registerMainFrame(hwnd uintptr, b *bridge, pm *popoutManager) {
	if hwnd == 0 {
		return
	}
	normal, _ := getWindowRect(hwnd)
	if isWindowMinimized(hwnd) || isWindowMaximized(hwnd) || isMinimizedSentinel(normal) {
		normal = WindowRect{}
	}
	mainFrameMu.Lock()
	mainFrames[hwnd] = &mainFrameState{
		hwnd:       hwnd,
		lastNormal: normal,
		bridge:     b,
		popouts:    pm,
	}
	mainFrameMu.Unlock()
}

func unregisterMainFrame(hwnd uintptr) {
	mainFrameMu.Lock()
	delete(mainFrames, hwnd)
	mainFrameMu.Unlock()
}

func lookupMainFrame(hwnd uintptr) *mainFrameState {
	mainFrameMu.RLock()
	st := mainFrames[hwnd]
	mainFrameMu.RUnlock()
	return st
}

func (s *mainFrameState) snapshotBounds() WindowBoundsState {
	s.mu.Lock()
	last := s.lastNormal
	s.mu.Unlock()
	state, updated := readWindowBoundsState(s.hwnd, last)
	if !isMinimizedSentinel(updated) {
		s.mu.Lock()
		s.lastNormal = updated
		s.mu.Unlock()
	}
	return state
}

func (s *mainFrameState) recordNormalIfRestored() {
	if isWindowMinimized(s.hwnd) || isWindowMaximized(s.hwnd) {
		return
	}
	if rc, ok := getWindowRect(s.hwnd); ok && !isMinimizedSentinel(rc) {
		s.mu.Lock()
		s.lastNormal = rc
		s.mu.Unlock()
	}
}

func (s *mainFrameState) handleDisplayChange() {
	s.mu.Lock()
	last := s.lastNormal
	s.mu.Unlock()
	updated, _ := ensureLiveWindowVisible(
		s.hwnd,
		s.hwnd,
		minWindowWidth,
		minWindowHeight,
		defaultWindowWidth,
		defaultWindowHeight,
		last,
	)
	if !isMinimizedSentinel(updated) {
		s.mu.Lock()
		s.lastNormal = updated
		s.mu.Unlock()
	}
	if s.popouts != nil {
		s.popouts.handleDisplayChange()
	}
}

// 在窗口所属线程安装自定义标题栏，保留 Windows 用于计算最大化工作区的窗口样式。
func hideCaption(hwnd uintptr) error {
	const (
		frameChanged       = 0x0020
		keepBoundsAndFocus = 0x0017
	)
	if ok, _, err := setFrameSubclass.Call(hwnd, frameSubclass, frameSubclass, 0); ok == 0 {
		return err
	}
	frameDLL.NewProc("SetWindowPos").Call(hwnd, 0, 0, 0, 0, 0, frameChanged|keepBoundsAndFocus)
	return nil
}

func callDefSubclass(hwnd, msg, wParam, lParam uintptr) uintptr {
	res, _, _ := defFrameSubclass.Call(hwnd, msg, wParam, lParam)
	return res
}

func applyFrameNCCalcSize(hwnd, msg, wParam, lParam uintptr, defCall func(uintptr, uintptr, uintptr, uintptr) uintptr) uintptr {
	// 两种参数格式均以待计算的 RECT 开头。沿用系统边框，只收回标题栏占用的高度。
	client := (*winRect)(ptrFromUintptr(lParam))
	bounds := *client
	result := defCall(hwnd, msg, wParam, lParam)
	if frame := bounds.Bottom - client.Bottom; frame > 0 {
		client.Top = bounds.Top + frame
	} else {
		client.Top = bounds.Top
	}
	return result
}

func applyFrameMinMaxInfo(
	hwnd, msg, wParam, lParam uintptr,
	minLogicalW, minLogicalH int32,
	defCall func(uintptr, uintptr, uintptr, uintptr) uintptr,
) uintptr {
	defCall(hwnd, msg, wParam, lParam)
	mmi := (*minMaxInfo)(ptrFromUintptr(lParam))
	dpi := windowDPI(hwnd)
	minW := scaleForDPI(minLogicalW, dpi)
	minH := scaleForDPI(minLogicalH, dpi)
	if mon, ok := monitorForWindow(hwnd); ok {
		if mon.WorkArea.Width > 0 && minW > mon.WorkArea.Width {
			minW = mon.WorkArea.Width
		}
		if mon.WorkArea.Height > 0 && minH > mon.WorkArea.Height {
			minH = mon.WorkArea.Height
		}
	}
	mmi.PtMinTrackSize.X = minW
	mmi.PtMinTrackSize.Y = minH
	return 0
}

func applyFrameDPIChanged(hwnd, lParam uintptr) {
	if !isWindowMaximized(hwnd) {
		suggested := (*winRect)(ptrFromUintptr(lParam))
		if suggested != nil {
			rc := suggested.toWindowRect()
			if !isMinimizedSentinel(rc) {
				setWindowRectPos(hwnd, rc, swpNoZOrder|swpNoActivate|swpFrameChanged)
				return
			}
		}
	}
	procSetWindowPos.Call(hwnd, 0, 0, 0, 0, 0, swpNoMove|swpNoSize|swpNoZOrder|swpNoActivate|swpFrameChanged)
}

//go:nocheckptr
func customFrameProc(hwnd, msg, wParam, lParam, subclassID, _ uintptr) uintptr {
	if tc := lookupTray(hwnd); tc != nil {
		if handled, result := tc.handleMessage(hwnd, msg, wParam, lParam); handled {
			return result
		}
	}
	st := lookupMainFrame(hwnd)
	switch msg {
	case wmPopoutDispatch:
		if st != nil && st.popouts != nil {
			st.popouts.drainUIDispatch()
		}
		return 0
	case wmNCDestroy:
		unregisterMainFrame(hwnd)
		removeSubclass.Call(hwnd, subclassID, subclassID)
	case wmDestroy:
		if st != nil && st.popouts != nil {
			st.popouts.closeAllOnUIThread("host_exit")
		}
	case wmNCCalcSize:
		return applyFrameNCCalcSize(hwnd, msg, wParam, lParam, callDefSubclass)
	case wmGetMinMaxInfo:
		return applyFrameMinMaxInfo(hwnd, msg, wParam, lParam, minWindowWidth, minWindowHeight, callDefSubclass)
	case wmDPIChanged:
		applyFrameDPIChanged(hwnd, lParam)
		if st != nil {
			st.recordNormalIfRestored()
			if st.popouts != nil {
				st.popouts.broadcastDisplayState("main_dpi")
			}
		}
		return 0
	case wmDisplayChange:
		if st != nil {
			st.handleDisplayChange()
		}
	case wmMove, wmSize, wmExitSizeMove:
		if st != nil {
			st.recordNormalIfRestored()
		}
	}
	return callDefSubclass(hwnd, msg, wParam, lParam)
}

// ptrFromUintptr 把回调参数中的整型地址还原为指针；lParam 由系统传入时本就是有效地址，
// 单独封装以避开 go vet 对 uintptr 直接转 unsafe.Pointer 的静态告警。
func ptrFromUintptr(u uintptr) unsafe.Pointer {
	return *(*unsafe.Pointer)(unsafe.Pointer(&u))
}

// focusWindow 把主窗还原（若已最小化）并置顶到前台，供 window.focus 事件激活已有窗口使用。
// 必须在窗口所属 UI 线程调用，避免跨线程操作窗口状态。
func focusWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	if isWindowMinimized(hwnd) {
		procShowWindow.Call(hwnd, windows.SW_RESTORE)
	} else {
		procShowWindow.Call(hwnd, windows.SW_SHOW)
	}
	curTid, _, _ := getCurrentThreadId.Call()
	var fgTid uintptr
	if fg, _, _ := procGetForegroundWindow.Call(); fg != 0 {
		fgTid, _, _ = getWindowThreadProcessId.Call(fg, 0)
	}
	if fgTid != 0 && fgTid != curTid {
		attached, _, _ := attachThreadInput.Call(curTid, fgTid, 1)
		bringWindowToTop.Call(hwnd)
		procSetForegroundWindow.Call(hwnd)
		if attached != 0 {
			attachThreadInput.Call(curTid, fgTid, 0)
		}
		return
	}
	bringWindowToTop.Call(hwnd)
	procSetForegroundWindow.Call(hwnd)
}

// closeWindow 向主窗投递 WM_CLOSE，让窗口走正常关闭流程优雅退出。
func closeWindow(hwnd uintptr) {
	if hwnd == 0 {
		return
	}
	postFrameMessage.Call(hwnd, wmClose, 0, 0)
}

// WebView2 的子窗口可能仍持有鼠标捕获，须在窗口线程释放后再交给系统拖动。
func dragWindow(hwnd uintptr) {
	const htCaption = 2
	down, _, _ := frameDLL.NewProc("GetAsyncKeyState").Call(1)
	if down&0x8000 == 0 {
		return
	}
	var pt struct{ X, Y int32 }
	if ok, _, _ := frameDLL.NewProc("GetCursorPos").Call(uintptr(unsafe.Pointer(&pt))); ok == 0 {
		return
	}
	frameDLL.NewProc("ReleaseCapture").Call()
	pos := uintptr(uint16(pt.X)) | uintptr(uint16(pt.Y))<<16
	postFrameMessage.Call(hwnd, wmNcLButtonDown, htCaption, pos)
}

func (b *bridge) ensureMainVisibleForRestore(ctx context.Context, hwnd uintptr) {
	if b.popouts == nil {
		return
	}
	_ = b.popouts.dispatchUI(ctx, func() {
		if st := lookupMainFrame(hwnd); st != nil {
			st.mu.Lock()
			last := st.lastNormal
			st.mu.Unlock()
			safe, _ := ensureLiveWindowVisible(hwnd, hwnd, minWindowWidth, minWindowHeight, defaultWindowWidth, defaultWindowHeight, last)
			if !isMinimizedSentinel(safe) {
				st.mu.Lock()
				st.lastNormal = safe
				st.mu.Unlock()
			}
		}
	})
}

func (b *bridge) handleWindowControl(w http.ResponseWriter, r *http.Request) {
	if !b.authorizeWindowRequest(w, r) {
		return
	}
	q := r.URL.Query()
	action := strings.TrimSpace(q.Get("action"))
	targetWindowID := strings.TrimSpace(q.Get("windowId"))
	if targetWindowID == "" {
		targetWindowID = strings.TrimSpace(r.Header.Get("X-MyAgent-Window-Id"))
	}
	targetPopoutID := strings.TrimSpace(q.Get("popoutId"))
	if targetPopoutID == "" {
		targetPopoutID = strings.TrimSpace(r.Header.Get("X-MyAgent-Popout-Id"))
	}

	if targetPopoutID != "" || (targetWindowID != "" && targetWindowID != b.windowID) {
		if b.popouts == nil {
			writeJSONError(w, http.StatusConflict, http.StatusConflict, "独立窗口宿主尚未就绪")
			return
		}
		info, status, err := b.popouts.control(r.Context(), targetPopoutID, targetWindowID, action)
		if err != nil {
			writeJSONError(w, status, status, err.Error())
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"maximized":  info.Bounds.Maximized,
			"minimized":  info.Bounds.Minimized,
			"focused":    info.Bounds.Focused,
			"normalRect": info.Bounds.NormalRect,
			"monitor":    info.Bounds.Monitor,
			"windowId":   info.WindowID,
			"popoutId":   info.PopoutID,
		})
		return
	}

	hwnd := b.owner.Load()
	if hwnd == 0 {
		writeJSONError(w, 409, 409, "窗口已关闭")
		return
	}
	zoomed := isWindowMaximized(hwnd)
	minimized := isWindowMinimized(hwnd)
	var command uintptr
	switch action {
	case "state":
	case "drag":
		if b.moveWindow != nil {
			b.moveWindow()
		}
	case "minimize":
		command = scMinimize
	case "maximize":
		command = scMaximize
	case "restore":
		if zoomed || minimized {
			b.ensureMainVisibleForRestore(r.Context(), hwnd)
		}
		command = scRestore
	case "toggle":
		command = scMaximize
		if zoomed {
			b.ensureMainVisibleForRestore(r.Context(), hwnd)
			command = scRestore
		}
	case "focus":
		if b.popouts != nil {
			_ = b.popouts.focusHWND(r.Context(), hwnd)
		} else {
			if minimized {
				procShowWindow.Call(hwnd, windows.SW_RESTORE)
			} else {
				procShowWindow.Call(hwnd, windows.SW_SHOW)
			}
			procSetForegroundWindow.Call(hwnd)
		}
	case "close":
		command = scClose
	default:
		writeJSONError(w, 400, 400, "未知窗口操作")
		return
	}
	if command != 0 {
		if ok, _, _ := postFrameMessage.Call(hwnd, wmSysCommand, command, 0); ok == 0 {
			writeJSONError(w, 500, 500, "窗口操作失败")
			return
		}
	}
	if st := lookupMainFrame(hwnd); st != nil {
		bounds := st.snapshotBounds()
		writeJSON(w, http.StatusOK, map[string]any{
			"maximized":  bounds.Maximized,
			"minimized":  bounds.Minimized,
			"focused":    bounds.Focused,
			"normalRect": bounds.NormalRect,
			"monitor":    bounds.Monitor,
			"windowId":   b.windowID,
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"maximized": zoomed,
		"minimized": minimized,
		"windowId":  b.windowID,
	})
}
