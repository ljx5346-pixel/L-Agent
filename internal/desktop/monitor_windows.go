package desktop

import (
	"sync"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	monitorDefaultToNull    = 0
	monitorDefaultToPrimary = 1
	monitorDefaultToNearest = 2
	monitorInfoPrimaryFlag  = 1

	mdtEffectiveDPI = 0
	defaultDPI      = 96

	// DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 = (DPI_AWARENESS_CONTEXT)-4
	dpiAwarenessContextPerMonitorV2 = ^uintptr(3)
	processPerMonitorDPIAware       = 2

	swpNoSize       = 0x0001
	swpNoMove       = 0x0002
	swpNoZOrder     = 0x0004
	swpNoActivate   = 0x0010
	swpFrameChanged = 0x0020
	swpShowWindow   = 0x0040

	// Windows 最小化时会把窗口置到 (-32000, -32000) 附近，绝不能当成正常恢复坐标保存。
	minimizedCoordSentinel = -30000

	logicalTitleBarHeight = 32
	logicalMinTitleWidth  = 120
	logicalMinTitleHeight = 20
)

var (
	user32MonDLL                 = windows.NewLazySystemDLL("user32.dll")
	procEnumDisplayMonitors      = user32MonDLL.NewProc("EnumDisplayMonitors")
	procGetMonitorInfoW          = user32MonDLL.NewProc("GetMonitorInfoW")
	procMonitorFromWindow        = user32MonDLL.NewProc("MonitorFromWindow")
	procMonitorFromRect          = user32MonDLL.NewProc("MonitorFromRect")
	procGetWindowRect            = user32MonDLL.NewProc("GetWindowRect")
	procGetClientRect            = user32MonDLL.NewProc("GetClientRect")
	procGetWindowPlacement       = user32MonDLL.NewProc("GetWindowPlacement")
	procSetWindowPos             = user32MonDLL.NewProc("SetWindowPos")
	procGetDpiForWindow          = user32MonDLL.NewProc("GetDpiForWindow")
	procSetProcessDpiCtx         = user32MonDLL.NewProc("SetProcessDpiAwarenessContext")
	procSetProcessDPIAware       = user32MonDLL.NewProc("SetProcessDPIAware")
	procGetForegroundWindow      = user32MonDLL.NewProc("GetForegroundWindow")
	procIsWindow                 = user32MonDLL.NewProc("IsWindow")
	procIsWindowVisible          = user32MonDLL.NewProc("IsWindowVisible")

	shcoreDLL              = windows.NewLazySystemDLL("shcore.dll")
	procGetDpiForMonitor   = shcoreDLL.NewProc("GetDpiForMonitor")
	procSetProcessDpiAware = shcoreDLL.NewProc("SetProcessDpiAwareness")

	monitorEnumMu     sync.Mutex
	monitorEnumResult []MonitorInfo
	monitorEnumCB     = windows.NewCallback(enumMonitorProc)
)

type winPoint struct {
	X, Y int32
}

type winRect struct {
	Left, Top, Right, Bottom int32
}

func (r winRect) width() int32  { return r.Right - r.Left }
func (r winRect) height() int32 { return r.Bottom - r.Top }

func (r winRect) toWindowRect() WindowRect {
	return WindowRect{
		X:      r.Left,
		Y:      r.Top,
		Width:  r.Right - r.Left,
		Height: r.Bottom - r.Top,
	}
}

type monitorInfoExW struct {
	CbSize    uint32
	RcMonitor winRect
	RcWork    winRect
	DwFlags   uint32
	SzDevice  [32]uint16
}

type windowPlacement struct {
	Length           uint32
	Flags            uint32
	ShowCmd          uint32
	PtMinPosition    winPoint
	PtMaxPosition    winPoint
	RcNormalPosition winRect
}

// WindowRect 表示屏幕物理像素坐标下的窗口矩形（允许负坐标，兼容主屏左侧或上方的副屏）。
type WindowRect struct {
	X      int32 `json:"x"`
	Y      int32 `json:"y"`
	Width  int32 `json:"width"`
	Height int32 `json:"height"`
}

func (r WindowRect) right() int32  { return r.X + r.Width }
func (r WindowRect) bottom() int32 { return r.Y + r.Height }

func (r WindowRect) toWinRect() winRect {
	return winRect{
		Left:   r.X,
		Top:    r.Y,
		Right:  r.X + r.Width,
		Bottom: r.Y + r.Height,
	}
}

func (r WindowRect) intersect(other WindowRect) WindowRect {
	left := maxInt32(r.X, other.X)
	top := maxInt32(r.Y, other.Y)
	right := minInt32(r.right(), other.right())
	bottom := minInt32(r.bottom(), other.bottom())
	if right <= left || bottom <= top {
		return WindowRect{}
	}
	return WindowRect{
		X:      left,
		Y:      top,
		Width:  right - left,
		Height: bottom - top,
	}
}

func (r WindowRect) area() int64 {
	if r.Width <= 0 || r.Height <= 0 {
		return 0
	}
	return int64(r.Width) * int64(r.Height)
}

// MonitorInfo 描述显示器工作区、全屏边界与 DPI 缩放倍率。
type MonitorInfo struct {
	ID       string     `json:"id"`
	Bounds   WindowRect `json:"bounds"`
	WorkArea WindowRect `json:"workArea"`
	DPI      uint32     `json:"dpi"`
	Scale    float64    `json:"scale"`
	Primary  bool       `json:"primary"`
}

// WindowBoundsState 描述窗口的正常恢复矩形、当前状态及所在显示器信息。
type WindowBoundsState struct {
	NormalRect WindowRect  `json:"normalRect"`
	Monitor    MonitorInfo `json:"monitor"`
	Maximized  bool        `json:"maximized"`
	Minimized  bool        `json:"minimized"`
	Focused    bool        `json:"focused"`
	Visible    bool        `json:"visible"`
}

// enablePerMonitorDPI 在创建任何原生窗口前启用 Per-Monitor V2 DPI 感知，
// 保证不同缩放比例的多屏之间移动与最大化时标题栏、鼠标坐标和 WebView2 画布一致。
func enablePerMonitorDPI() {
	if procSetProcessDpiCtx.Find() == nil {
		if ok, _, _ := procSetProcessDpiCtx.Call(dpiAwarenessContextPerMonitorV2); ok != 0 {
			return
		}
	}
	if procSetProcessDpiAware.Find() == nil {
		if hr, _, _ := procSetProcessDpiAware.Call(processPerMonitorDPIAware); hr == 0 {
			return
		}
	}
	if procSetProcessDPIAware.Find() == nil {
		procSetProcessDPIAware.Call()
	}
}

func windowDPI(hwnd uintptr) uint32 {
	if hwnd != 0 && procGetDpiForWindow.Find() == nil {
		if dpi, _, _ := procGetDpiForWindow.Call(hwnd); dpi > 0 {
			return uint32(dpi)
		}
	}
	if hwnd != 0 {
		if mon, ok := monitorForWindow(hwnd); ok && mon.DPI > 0 {
			return mon.DPI
		}
	}
	return defaultDPI
}

func monitorDPI(hMonitor uintptr) uint32 {
	if hMonitor != 0 && procGetDpiForMonitor.Find() == nil {
		var dpiX, dpiY uint32
		hr, _, _ := procGetDpiForMonitor.Call(
			hMonitor,
			mdtEffectiveDPI,
			uintptr(unsafe.Pointer(&dpiX)),
			uintptr(unsafe.Pointer(&dpiY)),
		)
		if int32(hr) >= 0 && dpiX > 0 {
			return dpiX
		}
	}
	return defaultDPI
}

func scaleForDPI(logicalPx int32, dpi uint32) int32 {
	if dpi == 0 {
		dpi = defaultDPI
	}
	return (logicalPx*int32(dpi) + defaultDPI/2) / defaultDPI
}

func enumMonitorProc(hMonitor, _, _, _ uintptr) uintptr {
	if info, ok := readMonitorInfo(hMonitor); ok {
		monitorEnumResult = append(monitorEnumResult, info)
	}
	return 1
}

func readMonitorInfo(hMonitor uintptr) (MonitorInfo, bool) {
	if hMonitor == 0 {
		return MonitorInfo{}, false
	}
	var mi monitorInfoExW
	mi.CbSize = uint32(unsafe.Sizeof(mi))
	ok, _, _ := procGetMonitorInfoW.Call(hMonitor, uintptr(unsafe.Pointer(&mi)))
	if ok == 0 {
		return MonitorInfo{}, false
	}
	dpi := monitorDPI(hMonitor)
	return MonitorInfo{
		ID:       windows.UTF16ToString(mi.SzDevice[:]),
		Bounds:   mi.RcMonitor.toWindowRect(),
		WorkArea: mi.RcWork.toWindowRect(),
		DPI:      dpi,
		Scale:    float64(dpi) / float64(defaultDPI),
		Primary:  mi.DwFlags&monitorInfoPrimaryFlag != 0,
	}, true
}

// listMonitors 枚举当前全部可用显示器及其工作区与 DPI。
func listMonitors() []MonitorInfo {
	monitorEnumMu.Lock()
	defer monitorEnumMu.Unlock()
	monitorEnumResult = nil
	procEnumDisplayMonitors.Call(0, 0, monitorEnumCB, 0)
	out := make([]MonitorInfo, len(monitorEnumResult))
	copy(out, monitorEnumResult)
	monitorEnumResult = nil
	return out
}

func monitorForWindow(hwnd uintptr) (MonitorInfo, bool) {
	if hwnd == 0 {
		return MonitorInfo{}, false
	}
	hMon, _, _ := procMonitorFromWindow.Call(hwnd, monitorDefaultToNearest)
	return readMonitorInfo(hMon)
}

func monitorForRect(rc WindowRect, defaultFlag uintptr) (MonitorInfo, bool) {
	wr := rc.toWinRect()
	hMon, _, _ := procMonitorFromRect.Call(uintptr(unsafe.Pointer(&wr)), defaultFlag)
	return readMonitorInfo(hMon)
}

func findMonitorByID(monitors []MonitorInfo, id string) (MonitorInfo, bool) {
	if id == "" {
		return MonitorInfo{}, false
	}
	for _, m := range monitors {
		if m.ID == id {
			return m, true
		}
	}
	return MonitorInfo{}, false
}

func primaryMonitor(monitors []MonitorInfo) (MonitorInfo, bool) {
	for _, m := range monitors {
		if m.Primary {
			return m, true
		}
	}
	if len(monitors) > 0 {
		return monitors[0], true
	}
	hMon, _, _ := procMonitorFromRect.Call(0, monitorDefaultToPrimary)
	return readMonitorInfo(hMon)
}

func isValidWindow(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	ok, _, _ := procIsWindow.Call(hwnd)
	return ok != 0
}

func isWindowMaximized(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	zoomed, _, _ := isZoomed.Call(hwnd)
	return zoomed != 0
}

func isWindowMinimized(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	iconic, _, _ := procIsIconic.Call(hwnd)
	return iconic != 0
}

func isWindowVisible(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	vis, _, _ := procIsWindowVisible.Call(hwnd)
	return vis != 0
}

func isWindowForeground(hwnd uintptr) bool {
	if hwnd == 0 {
		return false
	}
	fg, _, _ := procGetForegroundWindow.Call()
	return fg == hwnd
}

func getWindowRect(hwnd uintptr) (WindowRect, bool) {
	if hwnd == 0 {
		return WindowRect{}, false
	}
	var rc winRect
	ok, _, _ := procGetWindowRect.Call(hwnd, uintptr(unsafe.Pointer(&rc)))
	if ok == 0 {
		return WindowRect{}, false
	}
	return rc.toWindowRect(), true
}

func getWindowNormalPlacementRect(hwnd uintptr) (WindowRect, bool) {
	if hwnd == 0 {
		return WindowRect{}, false
	}
	var wp windowPlacement
	wp.Length = uint32(unsafe.Sizeof(wp))
	ok, _, _ := procGetWindowPlacement.Call(hwnd, uintptr(unsafe.Pointer(&wp)))
	if ok == 0 {
		return WindowRect{}, false
	}
	rc := wp.RcNormalPosition.toWindowRect()
	// GetWindowPlacement 返回工作区坐标，需加上所属显示器工作区相对屏幕坐标的偏移量。
	if mon, ok := monitorForWindow(hwnd); ok {
		rc.X += mon.WorkArea.X - mon.Bounds.X
		rc.Y += mon.WorkArea.Y - mon.Bounds.Y
	}
	if isMinimizedSentinel(rc) {
		return WindowRect{}, false
	}
	return rc, true
}

// isMinimizedSentinel 判断矩形是否为无效尺寸或 Windows 最小化哨兵坐标（-32000）。
func isMinimizedSentinel(rc WindowRect) bool {
	return rc.Width <= 0 || rc.Height <= 0 || rc.X <= minimizedCoordSentinel || rc.Y <= minimizedCoordSentinel
}

func titleBarGrabRect(rc WindowRect, dpi uint32) WindowRect {
	h := minInt32(rc.Height, scaleForDPI(logicalTitleBarHeight, dpi))
	if h < 1 {
		h = 1
	}
	return WindowRect{
		X:      rc.X,
		Y:      rc.Y,
		Width:  rc.Width,
		Height: h,
	}
}

func hasOperableTitleBarOnMonitor(rc WindowRect, mon MonitorInfo) bool {
	if isMinimizedSentinel(rc) {
		return false
	}
	dpi := mon.DPI
	if dpi == 0 {
		dpi = defaultDPI
	}
	grab := titleBarGrabRect(rc, dpi)
	inter := grab.intersect(mon.WorkArea)
	minW := minInt32(rc.Width, scaleForDPI(logicalMinTitleWidth, dpi))
	minH := minInt32(grab.Height, scaleForDPI(logicalMinTitleHeight, dpi))
	return inter.Width >= minW && inter.Height >= minH
}

func hasOperableTitleBar(rc WindowRect, monitors []MonitorInfo) (MonitorInfo, bool) {
	if isMinimizedSentinel(rc) {
		return MonitorInfo{}, false
	}
	var bestMon MonitorInfo
	var bestArea int64
	for _, m := range monitors {
		if !hasOperableTitleBarOnMonitor(rc, m) {
			continue
		}
		area := rc.intersect(m.WorkArea).area()
		if area > bestArea {
			bestArea = area
			bestMon = m
		}
	}
	if bestArea > 0 {
		return bestMon, true
	}
	return MonitorInfo{}, false
}

func pickFallbackMonitor(monitors []MonitorInfo, preferredID string, desired *WindowRect, fallbackHWND uintptr) (MonitorInfo, bool) {
	if m, ok := findMonitorByID(monitors, preferredID); ok {
		return m, true
	}
	if desired != nil && !isMinimizedSentinel(*desired) {
		if m, ok := monitorForRect(*desired, monitorDefaultToNearest); ok {
			return m, true
		}
	}
	if m, ok := monitorForWindow(fallbackHWND); ok {
		return m, true
	}
	return primaryMonitor(monitors)
}

// resolveSafeWindowRect 依据当前显示器工作区与 DPI 校验目标矩形：
// 保留合法负坐标，拒绝最小化坐标，并在目标显示器消失或标题栏不可达时迁回可见区域。
func resolveSafeWindowRect(
	desired *WindowRect,
	preferredMonitorID string,
	fallbackHWND uintptr,
	minLogicalW, minLogicalH, defLogicalW, defLogicalH int32,
) (WindowRect, MonitorInfo, bool) {
	monitors := listMonitors()
	if desired == nil || isMinimizedSentinel(*desired) {
		mon, ok := pickFallbackMonitor(monitors, preferredMonitorID, nil, fallbackHWND)
		if !ok {
			return WindowRect{X: 80, Y: 80, Width: defLogicalW, Height: defLogicalH}, MonitorInfo{DPI: defaultDPI, Scale: 1}, false
		}
		return defaultRectOnMonitor(mon, minLogicalW, minLogicalH, defLogicalW, defLogicalH), mon, false
	}

	if mon, ok := hasOperableTitleBar(*desired, monitors); ok {
		clamped := clampSizeToMonitor(*desired, mon, minLogicalW, minLogicalH)
		if !hasOperableTitleBarOnMonitor(clamped, mon) {
			clamped = clampRectIntoWorkArea(clamped, mon.WorkArea, mon.DPI)
		}
		return clamped, mon, clamped != *desired
	}

	mon, ok := pickFallbackMonitor(monitors, preferredMonitorID, desired, fallbackHWND)
	if !ok {
		return *desired, MonitorInfo{DPI: defaultDPI, Scale: 1}, false
	}
	migrated := clampSizeToMonitor(*desired, mon, minLogicalW, minLogicalH)
	migrated = clampRectIntoWorkArea(migrated, mon.WorkArea, mon.DPI)
	return migrated, mon, true
}

func defaultRectOnMonitor(mon MonitorInfo, minLogicalW, minLogicalH, defLogicalW, defLogicalH int32) WindowRect {
	work := mon.WorkArea
	if work.Width <= 0 || work.Height <= 0 {
		work = mon.Bounds
	}
	dpi := mon.DPI
	if dpi == 0 {
		dpi = defaultDPI
	}
	minW := minInt32(scaleForDPI(minLogicalW, dpi), work.Width)
	minH := minInt32(scaleForDPI(minLogicalH, dpi), work.Height)
	w := minInt32(scaleForDPI(defLogicalW, dpi), (work.Width*4)/5)
	h := minInt32(scaleForDPI(defLogicalH, dpi), (work.Height*4)/5)
	if w < minW {
		w = minW
	}
	if h < minH {
		h = minH
	}
	if w > work.Width {
		w = work.Width
	}
	if h > work.Height {
		h = work.Height
	}
	x := work.X + (work.Width-w)/2
	y := work.Y + (work.Height-h)/2
	return WindowRect{X: x, Y: y, Width: w, Height: h}
}

func clampSizeToMonitor(rc WindowRect, mon MonitorInfo, minLogicalW, minLogicalH int32) WindowRect {
	work := mon.WorkArea
	if work.Width <= 0 || work.Height <= 0 {
		return rc
	}
	dpi := mon.DPI
	if dpi == 0 {
		dpi = defaultDPI
	}
	minW := minInt32(scaleForDPI(minLogicalW, dpi), work.Width)
	minH := minInt32(scaleForDPI(minLogicalH, dpi), work.Height)
	if rc.Width < minW {
		rc.Width = minW
	}
	if rc.Height < minH {
		rc.Height = minH
	}
	if rc.Width > work.Width {
		rc.Width = work.Width
	}
	if rc.Height > work.Height {
		rc.Height = work.Height
	}
	return rc
}

func clampRectIntoWorkArea(rc WindowRect, work WindowRect, _ uint32) WindowRect {
	if work.Width <= 0 || work.Height <= 0 {
		return rc
	}
	if rc.Width > work.Width {
		rc.Width = work.Width
	}
	if rc.Height > work.Height {
		rc.Height = work.Height
	}
	if rc.X < work.X {
		rc.X = work.X
	}
	if rc.right() > work.right() {
		rc.X = work.right() - rc.Width
	}
	if rc.Y < work.Y {
		rc.Y = work.Y
	}
	if rc.bottom() > work.bottom() {
		rc.Y = work.bottom() - rc.Height
	}
	return rc
}

func setWindowRectPos(hwnd uintptr, rc WindowRect, flags uintptr) {
	if hwnd == 0 || isMinimizedSentinel(rc) {
		return
	}
	procSetWindowPos.Call(
		hwnd,
		0,
		uintptr(rc.X),
		uintptr(rc.Y),
		uintptr(rc.Width),
		uintptr(rc.Height),
		flags,
	)
}

func readWindowBoundsState(hwnd uintptr, lastNormal WindowRect) (WindowBoundsState, WindowRect) {
	minimized := isWindowMinimized(hwnd)
	maximized := isWindowMaximized(hwnd)
	visible := isWindowVisible(hwnd)
	focused := isWindowForeground(hwnd)

	normal := lastNormal
	if !minimized && !maximized {
		if cur, ok := getWindowRect(hwnd); ok && !isMinimizedSentinel(cur) {
			normal = cur
		}
	}
	if isMinimizedSentinel(normal) {
		if placed, ok := getWindowNormalPlacementRect(hwnd); ok {
			normal = placed
		}
	}

	mon, ok := monitorForWindow(hwnd)
	if !ok && !isMinimizedSentinel(normal) {
		mon, ok = monitorForRect(normal, monitorDefaultToNearest)
	}
	if !ok {
		mon, _ = primaryMonitor(listMonitors())
	}

	return WindowBoundsState{
		NormalRect: normal,
		Monitor:    mon,
		Maximized:  maximized,
		Minimized:  minimized,
		Focused:    focused,
		Visible:    visible,
	}, normal
}

// ensureLiveWindowVisible 在显示器变化或恢复窗口时校验目标可见性，
// 当所在显示器消失或标题栏离开工作区时把窗口迁回可见区域并保留可操作标题栏。
func ensureLiveWindowVisible(
	hwnd, fallbackHWND uintptr,
	minLogicalW, minLogicalH, defLogicalW, defLogicalH int32,
	lastNormal WindowRect,
) (WindowRect, bool) {
	if !isValidWindow(hwnd) {
		return lastNormal, false
	}
	monitors := listMonitors()
	if len(monitors) == 0 {
		return lastNormal, false
	}

	minimized := isWindowMinimized(hwnd)
	maximized := isWindowMaximized(hwnd)
	if minimized {
		if isMinimizedSentinel(lastNormal) {
			if placed, ok := getWindowNormalPlacementRect(hwnd); ok {
				lastNormal = placed
			}
		}
		if !isMinimizedSentinel(lastNormal) {
			if _, ok := hasOperableTitleBar(lastNormal, monitors); ok {
				return lastNormal, false
			}
		}
		safe, _, _ := resolveSafeWindowRect(&lastNormal, "", fallbackHWND, minLogicalW, minLogicalH, defLogicalW, defLogicalH)
		return safe, safe != lastNormal
	}

	if maximized {
		cur, hasCur := getWindowRect(hwnd)
		mon, hasMon := monitorForWindow(hwnd)
		// 最大化窗口允许四周多出系统缩放边框，只需主体与目标显示器工作区充分重叠且该显示器仍存在。
		if hasCur && hasMon && cur.intersect(mon.WorkArea).area() > 0 {
			safeNormal, _, normChanged := resolveSafeWindowRect(&lastNormal, mon.ID, fallbackHWND, minLogicalW, minLogicalH, defLogicalW, defLogicalH)
			return safeNormal, normChanged
		}
		safeNormal, _, _ := resolveSafeWindowRect(&lastNormal, "", fallbackHWND, minLogicalW, minLogicalH, defLogicalW, defLogicalH)
		procShowWindow.Call(hwnd, windows.SW_RESTORE)
		setWindowRectPos(hwnd, safeNormal, swpNoZOrder|swpNoActivate|swpFrameChanged)
		procShowWindow.Call(hwnd, windows.SW_MAXIMIZE)
		return safeNormal, true
	}

	cur, ok := getWindowRect(hwnd)
	if !ok || isMinimizedSentinel(cur) {
		cur = lastNormal
	}
	safe, _, changed := resolveSafeWindowRect(&cur, "", fallbackHWND, minLogicalW, minLogicalH, defLogicalW, defLogicalH)
	if changed || cur != safe {
		setWindowRectPos(hwnd, safe, swpNoZOrder|swpNoActivate|swpFrameChanged)
		return safe, true
	}
	return safe, false
}

func minInt32(a, b int32) int32 {
	if a < b {
		return a
	}
	return b
}

func maxInt32(a, b int32) int32 {
	if a > b {
		return a
	}
	return b
}
