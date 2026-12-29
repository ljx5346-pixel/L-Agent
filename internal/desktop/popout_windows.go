package desktop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"github.com/jchv/go-webview2/webviewloader"
	"golang.org/x/sys/windows"

	"github.com/ljx5346-pixel/L-Agent/internal/api"
)

const (
	popoutWindowClassName = "MyAgentPopoutWindow"
	minPopoutWidth        = 480
	minPopoutHeight       = 360
	defaultPopoutWidth    = 1040
	defaultPopoutHeight   = 760
	popoutOpenTimeout     = 15 * time.Second

	wsOverlappedWindow = 0x00CF0000
	idcArrow           = 32512
	sizeMinimized      = 1
	sizeMaximized      = 2

	coreWebView2FocusProgrammatic = 0
	coreWebView2PermClipboardRead = 6
)

var (
	kernel32PopDLL       = windows.NewLazySystemDLL("kernel32.dll")
	procGetModuleHandleW = kernel32PopDLL.NewProc("GetModuleHandleW")
	user32PopDLL         = windows.NewLazySystemDLL("user32.dll")
	procRegisterClassExW = user32PopDLL.NewProc("RegisterClassExW")
	procCreateWindowExW  = user32PopDLL.NewProc("CreateWindowExW")
	procDefWindowProcW   = user32PopDLL.NewProc("DefWindowProcW")
	procUpdateWindow     = user32PopDLL.NewProc("UpdateWindow")
	procSetFocus         = user32PopDLL.NewProc("SetFocus")
	procLoadCursorW      = user32PopDLL.NewProc("LoadCursorW")
	procSetWindowTextW   = user32PopDLL.NewProc("SetWindowTextW")

	popoutClassOnce sync.Once
	popoutClassErr  error
	popoutWndCB     = windows.NewCallback(popoutWndProc)

	popoutByHWNDMu sync.RWMutex
	popoutByHWND   = make(map[uintptr]*popoutWindow)

	comHandlerMu  sync.RWMutex
	comHandlerSeq uintptr
	comEnvOwners  = make(map[uintptr]*popoutManager)
	comWinOwners  = make(map[uintptr]*popoutWindow)
)

// PopoutBoundsInput 是打开、恢复或更新独立窗口边界时的输入参数。
type PopoutBoundsInput struct {
	X         *int32 `json:"x,omitempty"`
	Y         *int32 `json:"y,omitempty"`
	Width     *int32 `json:"width,omitempty"`
	Height    *int32 `json:"height,omitempty"`
	Maximized *bool  `json:"maximized,omitempty"`
	MonitorID string `json:"monitorId,omitempty"`
}

// PopoutOpenRequest 是创建或聚焦独立窗口的请求参数。
type PopoutOpenRequest struct {
	WorkspacePath string             `json:"workspacePath"`
	Host          string             `json:"host"`
	WindowID      string             `json:"windowId"`
	PopoutID      string             `json:"popoutId"`
	PaneID        string             `json:"paneId"`
	Kind          string             `json:"kind"`
	DesignID      string             `json:"designId"`
	Revision      int                `json:"revision"`
	// PaneProps 透传窗格类型各自需要的标识符（如 sessionId、termId、logRunId），
	// 独立窗口加载时原样带在 URL 上，由前端按 kind 解析使用。键值均为安全字符集的短字符串，
	// 不信任也不解释其内容，只做转发；避免再为每种新窗格类型单独加专属字段。
	PaneProps map[string]string `json:"paneProps,omitempty"`
	Title         string             `json:"title"`
	URL           string             `json:"url"`
	Bounds        *PopoutBoundsInput `json:"bounds,omitempty"`
	// Immediate 为真时，open 在原生窗口创建并显示后立刻返回，不等待 WebView2 环境、控制器
	// 创建与页面导航完成；返回的 Window.Ready 为 false，内容稍后通过 popout.opened/popout.ready
	// 事件补齐。仅供“拖拽浮动面板越界即时转为独立窗口跟手移动”等需要零延迟窗口外壳的场景使用；
	// 省略或为 false 时行为与之前完全一致（等待内容就绪才返回）。
	Immediate bool `json:"immediate,omitempty"`
}

// PopoutControlRequest 是独立窗口控制、就绪或边界请求体。
type PopoutControlRequest struct {
	WorkspacePath string             `json:"workspacePath"`
	Host          string             `json:"host"`
	WindowID      string             `json:"windowId"`
	PopoutID      string             `json:"popoutId"`
	Action        string             `json:"action"`
	OK            *bool              `json:"ok,omitempty"`
	Error         string             `json:"error,omitempty"`
	Reason        string             `json:"reason,omitempty"`
	Bounds        *PopoutBoundsInput `json:"bounds,omitempty"`
}

// PopoutWindowInfo 对外暴露的独立窗口快照，供宿主桥接与 S15 使用。
type PopoutWindowInfo struct {
	PopoutID       string            `json:"popoutId"`
	WindowID       string            `json:"windowId"`
	HWND           uint64            `json:"hwnd"`
	Kind           string            `json:"kind"`
	PaneID         string            `json:"paneId"`
	DesignID       string            `json:"designId,omitempty"`
	// PaneProps 是创建该独立窗口时携带的窗格类型专属标识符，bootstrap 响应据此透传给前端。
	PaneProps      map[string]string `json:"paneProps,omitempty"`
	DesignRevision int               `json:"designRevision,omitempty"`
	WorkspacePath  string            `json:"workspacePath"`
	Title          string            `json:"title"`
	NavReady       bool              `json:"navReady"`
	AppReady       bool              `json:"appReady"`
	Ready          bool              `json:"ready"`
	Bounds         WindowBoundsState `json:"bounds"`
}

// PopoutOpenResult 是打开/复用独立窗口的响应。
type PopoutOpenResult struct {
	Created    bool             `json:"created"`
	Idempotent bool             `json:"idempotent"`
	Migrated   bool             `json:"migrated"`
	Window     PopoutWindowInfo `json:"window"`
}

type wndClassExW struct {
	CbSize        uint32
	Style         uint32
	LpfnWndProc   uintptr
	CbClsExtra    int32
	CbWndExtra    int32
	HInstance     uintptr
	HIcon         uintptr
	HCursor       uintptr
	HbrBackground uintptr
	LpszMenuName  *uint16
	LpszClassName *uint16
	HIconSm       uintptr
}

type comIUnknownVtbl struct {
	QueryInterface uintptr
	AddRef         uintptr
	Release        uintptr
}

type comEnvVtbl struct {
	comIUnknownVtbl
	CreateCoreWebView2Controller uintptr
	CreateWebResourceResponse    uintptr
}

type comWebViewEnv struct {
	vtbl *comEnvVtbl
}

type comControllerVtbl struct {
	comIUnknownVtbl
	GetIsVisible                      uintptr
	PutIsVisible                      uintptr
	GetBounds                         uintptr
	PutBounds                         uintptr
	GetZoomFactor                     uintptr
	PutZoomFactor                     uintptr
	AddZoomFactorChanged              uintptr
	RemoveZoomFactorChanged           uintptr
	SetBoundsAndZoomFactor            uintptr
	MoveFocus                         uintptr
	AddMoveFocusRequested             uintptr
	RemoveMoveFocusRequested          uintptr
	AddGotFocus                       uintptr
	RemoveGotFocus                    uintptr
	AddLostFocus                      uintptr
	RemoveLostFocus                   uintptr
	AddAcceleratorKeyPressed          uintptr
	RemoveAcceleratorKeyPressed       uintptr
	GetParentWindow                   uintptr
	PutParentWindow                   uintptr
	NotifyParentWindowPositionChanged uintptr
	Close                             uintptr
	GetCoreWebView2                   uintptr
}

type comWebViewController struct {
	vtbl *comControllerVtbl
}

type comWebViewVtbl struct {
	comIUnknownVtbl
	GetSettings                            uintptr
	GetSource                              uintptr
	Navigate                               uintptr
	NavigateToString                       uintptr
	AddNavigationStarting                  uintptr
	RemoveNavigationStarting               uintptr
	AddContentLoading                      uintptr
	RemoveContentLoading                   uintptr
	AddSourceChanged                       uintptr
	RemoveSourceChanged                    uintptr
	AddHistoryChanged                      uintptr
	RemoveHistoryChanged                   uintptr
	AddNavigationCompleted                 uintptr
	RemoveNavigationCompleted              uintptr
	AddFrameNavigationStarting             uintptr
	RemoveFrameNavigationStarting          uintptr
	AddFrameNavigationCompleted            uintptr
	RemoveFrameNavigationCompleted         uintptr
	AddScriptDialogOpening                 uintptr
	RemoveScriptDialogOpening              uintptr
	AddPermissionRequested                 uintptr
	RemovePermissionRequested              uintptr
	AddProcessFailed                       uintptr
	RemoveProcessFailed                    uintptr
	AddScriptToExecuteOnDocumentCreated    uintptr
	RemoveScriptToExecuteOnDocumentCreated uintptr
	ExecuteScript                          uintptr
	CapturePreview                         uintptr
	Reload                                 uintptr
	PostWebMessageAsJSON                   uintptr
	PostWebMessageAsString                 uintptr
	AddWebMessageReceived                  uintptr
	RemoveWebMessageReceived               uintptr
	CallDevToolsProtocolMethod             uintptr
	GetBrowserProcessID                    uintptr
	GetCanGoBack                           uintptr
	GetCanGoForward                        uintptr
	GoBack                                 uintptr
	GoForward                              uintptr
	GetDevToolsProtocolEventReceiver       uintptr
	Stop                                   uintptr
	AddNewWindowRequested                  uintptr
	RemoveNewWindowRequested               uintptr
	AddDocumentTitleChanged                uintptr
	RemoveDocumentTitleChanged             uintptr
	GetDocumentTitle                       uintptr
	AddHostObjectToScript                  uintptr
	RemoveHostObjectFromScript             uintptr
	OpenDevToolsWindow                     uintptr
	AddContainsFullScreenElementChanged    uintptr
	RemoveContainsFullScreenElementChanged uintptr
	GetContainsFullScreenElement           uintptr
	AddWebResourceRequested                uintptr
	RemoveWebResourceRequested             uintptr
	AddWebResourceRequestedFilter          uintptr
	RemoveWebResourceRequestedFilter       uintptr
	AddWindowCloseRequested                uintptr
	RemoveWindowCloseRequested             uintptr
}

type comWebView struct {
	vtbl *comWebViewVtbl
}

type comSettingsVtbl struct {
	comIUnknownVtbl
	GetIsScriptEnabled                uintptr
	PutIsScriptEnabled                uintptr
	GetIsWebMessageEnabled            uintptr
	PutIsWebMessageEnabled            uintptr
	GetAreDefaultScriptDialogsEnabled uintptr
	PutAreDefaultScriptDialogsEnabled uintptr
	GetIsStatusBarEnabled             uintptr
	PutIsStatusBarEnabled             uintptr
	GetAreDevToolsEnabled             uintptr
	PutAreDevToolsEnabled             uintptr
	GetAreDefaultContextMenusEnabled  uintptr
	PutAreDefaultContextMenusEnabled  uintptr
}

type comWebViewSettings struct {
	vtbl *comSettingsVtbl
}

type comNavCompletedArgsVtbl struct {
	comIUnknownVtbl
	GetIsSuccess      uintptr
	GetWebErrorStatus uintptr
	GetNavigationId   uintptr
}

type comNavCompletedArgs struct {
	vtbl *comNavCompletedArgsVtbl
}

type comPermissionArgsVtbl struct {
	comIUnknownVtbl
	GetURI             uintptr
	GetPermissionKind  uintptr
	GetIsUserInitiated uintptr
	GetState           uintptr
	PutState           uintptr
}

type comPermissionArgs struct {
	vtbl *comPermissionArgsVtbl
}

type comNewWindowArgsVtbl struct {
	comIUnknownVtbl
	GetURI             uintptr
	PutNewWindow       uintptr
	GetNewWindow       uintptr
	PutHandled         uintptr
	GetHandled         uintptr
	GetIsUserInitiated uintptr
}

type comNewWindowArgs struct {
	vtbl *comNewWindowArgsVtbl
}

type comCallbackVtbl struct {
	comIUnknownVtbl
	Invoke uintptr
}

type comCallbackObject struct {
	vtbl *comCallbackVtbl
	id   uintptr
}

var (
	envCompletedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onEnvCompleted),
	}
	ctrlCompletedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onControllerCompleted),
	}
	navCompletedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onNavigationCompleted),
	}
	permRequestedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onPermissionRequested),
	}
	newWindowRequestedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onNewWindowRequested),
	}
	windowCloseRequestedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onWindowCloseRequested),
	}
	processFailedVtbl = comCallbackVtbl{
		comIUnknownVtbl: comIUnknownVtbl{
			QueryInterface: windows.NewCallback(comQueryInterface),
			AddRef:         windows.NewCallback(comAddRef),
			Release:        windows.NewCallback(comRelease),
		},
		Invoke: windows.NewCallback(onProcessFailed),
	}
)

func comQueryInterface(_, _, _ uintptr) uintptr { return 0 }
func comAddRef(_ uintptr) uintptr               { return 1 }
func comRelease(_ uintptr) uintptr              { return 1 }

type popoutConfig struct {
	bridge    *bridge
	debug     bool
	dataPath  string
	devURL    string
	bridgeURL string
	token     string
	log       *slog.Logger
}

type popoutManager struct {
	cfg popoutConfig
	log *slog.Logger

	mu              sync.Mutex
	closed          bool
	byPopoutID      map[string]*popoutWindow
	byWindowID      map[string]*popoutWindow
	uiQueue         []func()
	env             *comWebViewEnv
	envHandler      *comCallbackObject
	envHandlerID    uintptr
	envInitializing bool
	envWaiters      []*popoutWindow
	envPinner       runtime.Pinner
}

type popoutOpenOutcome struct {
	info     PopoutWindowInfo
	migrated bool
	err      error
}

type popoutWindow struct {
	mgr            *popoutManager
	popoutID       string
	windowID       string
	// immediate 为真时，原生窗口一创建显示即视为“已打开”，不等待 WebView2 就绪；
	// 内容后续仍按原流程异步加载，完成后通过事件通知前端，不再二次触发 open 的等待方。
	immediate      bool
	kind           string
	paneID         string
	designID       string
	designRevision int
	// paneProps 保存创建时携带的窗格类型专属标识符，供 bootstrap 响应回传给独立窗口前端。
	paneProps      map[string]string
	workspacePath  string
	title          string
	targetURL      string
	startMaximized bool

	hwnd        uintptr
	cleanupIcon func()
	controller  *comWebViewController
	webview     *comWebView

	comID         uintptr
	ctrlHandler   *comCallbackObject
	navHandler    *comCallbackObject
	permHandler   *comCallbackObject
	newWinHandler *comCallbackObject
	closeHandler  *comCallbackObject
	failHandler   *comCallbackObject
	pinner        runtime.Pinner
	ctrlPending   bool

	navToken         int64
	navRegistered    bool
	permToken        int64
	permRegistered   bool
	newWinToken      int64
	newWinRegistered bool
	closeToken       int64
	closeRegistered  bool
	failToken        int64
	failRegistered   bool

	mu            sync.Mutex
	lastNormal    WindowRect
	navReady      bool
	appReady      bool
	openedEmitted bool
	failedEmitted bool
	closing       bool
	destroyed     bool
	closeReason   string
	openWaiters   []chan popoutOpenOutcome
	openSettled   bool
}

func newPopoutManager(cfg popoutConfig) *popoutManager {
	if cfg.log == nil {
		cfg.log = slog.New(slog.DiscardHandler)
	}
	return &popoutManager{
		cfg:        cfg,
		log:        cfg.log,
		byPopoutID: make(map[string]*popoutWindow),
		byWindowID: make(map[string]*popoutWindow),
	}
}

func ensurePopoutWindowClass() error {
	popoutClassOnce.Do(func() {
		var hinst uintptr
		procGetModuleHandleW.Call(0, uintptr(unsafe.Pointer(&hinst)))
		clsName, err := windows.UTF16PtrFromString(popoutWindowClassName)
		if err != nil {
			popoutClassErr = err
			return
		}
		cursor, _, _ := procLoadCursorW.Call(0, idcArrow)
		wc := wndClassExW{
			CbSize:        uint32(unsafe.Sizeof(wndClassExW{})),
			LpfnWndProc:   popoutWndCB,
			HInstance:     hinst,
			HCursor:       cursor,
			LpszClassName: clsName,
		}
		atom, _, regErr := procRegisterClassExW.Call(uintptr(unsafe.Pointer(&wc)))
		if atom == 0 {
			popoutClassErr = fmt.Errorf("注册独立窗口类失败：%w", regErr)
		}
	})
	return popoutClassErr
}

// dispatchUI 把操作投递到拥有原生消息循环的 UI 线程执行。
func (pm *popoutManager) dispatchUI(ctx context.Context, fn func()) error {
	if pm == nil || pm.cfg.bridge == nil {
		return errors.New("桌面宿主尚未初始化")
	}
	owner := pm.cfg.bridge.owner.Load()
	if owner == 0 || !isValidWindow(owner) {
		return errors.New("主窗口已关闭或尚未就绪")
	}
	done := make(chan struct{})
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		return errors.New("桌面宿主正在退出")
	}
	pm.uiQueue = append(pm.uiQueue, func() {
		defer close(done)
		fn()
	})
	pm.mu.Unlock()

	if ok, _, _ := postFrameMessage.Call(owner, wmPopoutDispatch, 0, 0); ok == 0 {
		return errors.New("投递 UI 线程消息失败")
	}
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (pm *popoutManager) drainUIDispatch() {
	for {
		pm.mu.Lock()
		if len(pm.uiQueue) == 0 {
			pm.mu.Unlock()
			return
		}
		q := pm.uiQueue
		pm.uiQueue = nil
		pm.mu.Unlock()
		for _, fn := range q {
			fn()
		}
	}
}

func (pm *popoutManager) open(ctx context.Context, workspace string, req PopoutOpenRequest) (PopoutOpenResult, int, error) {
	if strings.TrimSpace(req.URL) != "" {
		return PopoutOpenResult{}, http.StatusBadRequest, errors.New("禁止指定任意启动 URL")
	}
	paneID := strings.TrimSpace(req.PaneID)
	if !isSafePopoutToken(paneID) {
		return PopoutOpenResult{}, http.StatusBadRequest, errors.New("paneId 非法或缺失")
	}
	popoutID := strings.TrimSpace(req.PopoutID)
	if popoutID == "" {
		popoutID = paneID
	} else if !isSafePopoutToken(popoutID) {
		return PopoutOpenResult{}, http.StatusBadRequest, errors.New("popoutId 非法")
	}
	kind := strings.ToLower(strings.TrimSpace(req.Kind))
	if kind == "" {
		kind = "design"
	}
	switch kind {
	case "design", "session", "slices", "logs", "terminal", "automation", "weixin", "gallery":
		// 支持的独立窗口承载类型，与前端 PaneKind 对齐。
	default:
		return PopoutOpenResult{}, http.StatusBadRequest, errors.New("暂不支持该窗格类型的独立窗口")
	}
	designID := strings.TrimSpace(req.DesignID)
	if designID != "" && !isSafePopoutToken(designID) {
		return PopoutOpenResult{}, http.StatusBadRequest, errors.New("designId 非法")
	}
	paneProps := make(map[string]string, len(req.PaneProps))
	for key, value := range req.PaneProps {
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if key == "" || value == "" || !isSafePopoutToken(key) || !isSafePopoutToken(value) {
			continue
		}
		paneProps[key] = value
	}
	if req.Revision < 0 {
		return PopoutOpenResult{}, http.StatusBadRequest, errors.New("revision 不能为负数")
	}
	title := sanitizeWindowTitle(req.Title, "L · 设计稿")

	var (
		existing        *popoutWindow
		waitCh          chan popoutOpenOutcome
		newWin          *popoutWindow
		initialMigrated bool
	)

	err := pm.dispatchUI(ctx, func() {
		if match := pm.findExistingLocked(popoutID, workspace, kind, designID, req.Revision); match != nil {
			existing = match
			if match.isOpened() {
				pm.focusWindowOnUIThread(match, false)
			}
			return
		}

		winID, idErr := generateWindowID()
		if idErr != nil {
			waitCh = make(chan popoutOpenOutcome, 1)
			waitCh <- popoutOpenOutcome{err: idErr}
			return
		}
		targetURL, urlErr := buildPopoutTargetURL(pm.cfg.bridgeURL, pm.cfg.token, pm.cfg.devURL, popoutURLParams{
			popoutID: popoutID,
			windowID: winID,
			paneID:   paneID,
			kind:     kind,
			designID: designID,
			revision: req.Revision,
			paneProps: paneProps,
		})
		if urlErr != nil {
			waitCh = make(chan popoutOpenOutcome, 1)
			waitCh <- popoutOpenOutcome{err: urlErr}
			return
		}

		var desiredRect *WindowRect
		var preferredMon string
		var startMax bool
		if req.Bounds != nil {
			preferredMon = strings.TrimSpace(req.Bounds.MonitorID)
			if req.Bounds.Maximized != nil {
				startMax = *req.Bounds.Maximized
			}
			desiredRect = rectFromBoundsInput(req.Bounds)
		}
		owner := pm.cfg.bridge.owner.Load()
		safeRect, _, migrated := resolveSafeWindowRect(
			desiredRect,
			preferredMon,
			owner,
			minPopoutWidth,
			minPopoutHeight,
			defaultPopoutWidth,
			defaultPopoutHeight,
		)
		initialMigrated = migrated

		p := &popoutWindow{
			mgr:            pm,
			popoutID:       popoutID,
			windowID:       winID,
			kind:           kind,
			paneID:         paneID,
			designID:       designID,
			paneProps:      paneProps,
			designRevision: req.Revision,
			workspacePath:  workspace,
			title:          title,
			targetURL:      targetURL,
			startMaximized: startMax,
			immediate:      req.Immediate,
			lastNormal:     safeRect,
		}
		waitCh = make(chan popoutOpenOutcome, 1)
		p.openWaiters = append(p.openWaiters, waitCh)

		if createErr := pm.startCreateOnUIThread(p, safeRect); createErr != nil {
			p.settleOpenWaiters(PopoutWindowInfo{}, false, createErr)
			return
		}
		newWin = p
	})
	if err != nil {
		return PopoutOpenResult{}, http.StatusConflict, err
	}

	if existing != nil {
		// 若已有相同独立窗口正在异步创建中，等待它就绪后再聚焦返回，保证并发重复请求幂等。
		if ch := existing.subscribeOpenWaiter(); ch != nil {
			select {
			case out := <-ch:
				if out.err != nil {
					return PopoutOpenResult{}, http.StatusInternalServerError, out.err
				}
				_ = pm.dispatchUI(ctx, func() {
					pm.focusWindowOnUIThread(existing, false)
				})
				return PopoutOpenResult{Created: false, Idempotent: true, Migrated: out.migrated, Window: existing.snapshot()}, http.StatusOK, nil
			case <-ctx.Done():
				return PopoutOpenResult{}, http.StatusGatewayTimeout, ctx.Err()
			}
		}
		return PopoutOpenResult{
			Created:    false,
			Idempotent: true,
			Window:     existing.snapshot(),
		}, http.StatusOK, nil
	}

	waitCtx, cancel := context.WithTimeout(ctx, popoutOpenTimeout)
	defer cancel()
	select {
	case out := <-waitCh:
		if out.err != nil {
			if newWin != nil {
				_ = pm.dispatchUI(context.Background(), func() {
					newWin.abortCreationOnUIThread(out.err.Error())
				})
			}
			return PopoutOpenResult{}, http.StatusInternalServerError, out.err
		}
		return PopoutOpenResult{
			Created:    true,
			Idempotent: false,
			Migrated:   initialMigrated || out.migrated,
			Window:     out.info,
		}, http.StatusOK, nil
	case <-waitCtx.Done():
		if newWin != nil {
			_ = pm.dispatchUI(context.Background(), func() {
				newWin.abortCreationOnUIThread("创建独立窗口超时")
			})
		}
		return PopoutOpenResult{}, http.StatusGatewayTimeout, errors.New("创建独立窗口超时")
	}
}

func (pm *popoutManager) findExistingLocked(popoutID, workspace, kind, designID string, revision int) *popoutWindow {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if p, ok := pm.byPopoutID[popoutID]; ok && !p.isClosingOrDestroyed() {
		return p
	}
	if kind == "design" && designID != "" {
		for _, p := range pm.byPopoutID {
			if p.isClosingOrDestroyed() {
				continue
			}
			if strings.EqualFold(p.workspacePath, workspace) &&
				p.kind == kind &&
				p.designID == designID &&
				p.designRevision == revision {
				return p
			}
		}
	}
	return nil
}

func (pm *popoutManager) startCreateOnUIThread(p *popoutWindow, initialRect WindowRect) error {
	if err := ensurePopoutWindowClass(); err != nil {
		return err
	}
	var hinst uintptr
	procGetModuleHandleW.Call(0, uintptr(unsafe.Pointer(&hinst)))
	clsName, err := windows.UTF16PtrFromString(popoutWindowClassName)
	if err != nil {
		return err
	}
	titlePtr, err := windows.UTF16PtrFromString(p.title)
	if err != nil {
		return err
	}
	hwnd, _, createErr := procCreateWindowExW.Call(
		0,
		uintptr(unsafe.Pointer(clsName)),
		uintptr(unsafe.Pointer(titlePtr)),
		wsOverlappedWindow,
		uintptr(initialRect.X),
		uintptr(initialRect.Y),
		uintptr(initialRect.Width),
		uintptr(initialRect.Height),
		0,
		0,
		hinst,
		0,
	)
	if hwnd == 0 {
		return fmt.Errorf("创建独立原生窗口失败：%w", createErr)
	}
	p.hwnd = hwnd
	p.cleanupIcon = applyWindowIcon(hwnd)
	// 先触发布局边框计算，避免随后显示窗口时闪烁系统标题栏。
	setWindowRectPos(hwnd, initialRect, swpNoZOrder|swpNoActivate|swpFrameChanged)

	registerPopoutByHWND(hwnd, p)
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		unregisterPopoutByHWND(hwnd)
		p.cleanupIcon()
		procDestroyWindow.Call(hwnd)
		return errors.New("桌面宿主正在退出")
	}
	pm.byPopoutID[p.popoutID] = p
	pm.byWindowID[p.windowID] = p
	pm.mu.Unlock()

	if p.immediate {
		// 立即态：原生窗口壳注册完成后立刻显示并视为“已打开”，不等待 WebView2 环境/控制器/导航
		// 完成，让调用方能在内容还没就绪前就对该 HWND 发起拖拽等窗口级操作（跨显示器移动不受影响，
		// 这些操作只依赖 HWND 有效，不依赖页面内容）。内容就绪后仍通过 popout.opened/ready 补发事件；
		// settleOpenWaiters 自带幂等保护，后续真正就绪时的二次调用会被安全地忽略，不会重复触发等待方。
		procShowWindow.Call(hwnd, windows.SW_SHOW)
		procUpdateWindow.Call(hwnd)
		p.settleOpenWaiters(p.snapshot(), false, nil)
	}

	p.initCOMCallbacks()

	pm.mu.Lock()
	env := pm.env
	if env != nil {
		pm.mu.Unlock()
		return p.createController(env)
	}
	pm.envWaiters = append(pm.envWaiters, p)
	alreadyStarting := pm.envInitializing
	if !alreadyStarting {
		pm.envInitializing = true
		if pm.envHandler == nil {
			id := registerEnvOwner(pm)
			pm.envHandlerID = id
			pm.envHandler = &comCallbackObject{vtbl: &envCompletedVtbl, id: id}
			pm.envPinner.Pin(pm.envHandler)
		}
	}
	envHandler := pm.envHandler
	pm.mu.Unlock()

	if alreadyStarting {
		return nil
	}

	dataPathPtr, err := windows.UTF16PtrFromString(pm.cfg.dataPath)
	if err != nil {
		pm.failPendingEnvWaiters(err)
		return err
	}
	hr, callErr := webviewloader.CreateCoreWebView2EnvironmentWithOptions(
		nil,
		dataPathPtr,
		0,
		uintptr(unsafe.Pointer(envHandler)),
	)
	if callErr != nil {
		pm.failPendingEnvWaiters(callErr)
		return callErr
	}
	if int32(hr) < 0 {
		err := fmt.Errorf("初始化 WebView2 环境失败（0x%08X）", uint32(hr))
		pm.failPendingEnvWaiters(err)
		return err
	}
	return nil
}

func (pm *popoutManager) failPendingEnvWaiters(err error) {
	pm.mu.Lock()
	pm.envInitializing = false
	waiters := pm.envWaiters
	pm.envWaiters = nil
	pm.mu.Unlock()

	for _, p := range waiters {
		p.failAndDestroyOnUIThread(err.Error())
	}
}

func (p *popoutWindow) initCOMCallbacks() {
	p.comID = registerWinOwner(p)
	p.ctrlHandler = &comCallbackObject{vtbl: &ctrlCompletedVtbl, id: p.comID}
	p.navHandler = &comCallbackObject{vtbl: &navCompletedVtbl, id: p.comID}
	p.permHandler = &comCallbackObject{vtbl: &permRequestedVtbl, id: p.comID}
	p.newWinHandler = &comCallbackObject{vtbl: &newWindowRequestedVtbl, id: p.comID}
	p.closeHandler = &comCallbackObject{vtbl: &windowCloseRequestedVtbl, id: p.comID}
	p.failHandler = &comCallbackObject{vtbl: &processFailedVtbl, id: p.comID}
	p.pinner.Pin(p.ctrlHandler)
	p.pinner.Pin(p.navHandler)
	p.pinner.Pin(p.permHandler)
	p.pinner.Pin(p.newWinHandler)
	p.pinner.Pin(p.closeHandler)
	p.pinner.Pin(p.failHandler)
}

func (p *popoutWindow) releaseCOMCallbacks() {
	if p.comID != 0 {
		unregisterWinOwner(p.comID)
		p.comID = 0
	}
	p.pinner.Unpin()
}

func (p *popoutWindow) createController(env *comWebViewEnv) error {
	if env == nil || p.isClosingOrDestroyed() {
		return errors.New("独立窗口已取消创建")
	}
	p.ctrlPending = true
	hr, _, _ := syscall.SyscallN(
		env.vtbl.CreateCoreWebView2Controller,
		uintptr(unsafe.Pointer(env)),
		p.hwnd,
		uintptr(unsafe.Pointer(p.ctrlHandler)),
	)
	if int32(hr) < 0 {
		p.ctrlPending = false
		return fmt.Errorf("创建 WebView2 控制器失败（0x%08X）", uint32(hr))
	}
	return nil
}

func (p *popoutWindow) onEnvReady(env *comWebViewEnv) {
	if err := p.createController(env); err != nil {
		p.failAndDestroyOnUIThread(err.Error())
	}
}

func (p *popoutWindow) onControllerCreated(res uintptr, ctrl *comWebViewController) {
	p.ctrlPending = false
	if int32(res) < 0 || ctrl == nil {
		if p.isDestroyed() {
			p.releaseCOMCallbacks()
			return
		}
		p.failAndDestroyOnUIThread(fmt.Sprintf("创建独立窗口 WebView2 控制器失败（0x%08X）", uint32(res)))
		return
	}
	if p.isClosingOrDestroyed() || !isValidWindow(p.hwnd) {
		syscall.SyscallN(ctrl.vtbl.AddRef, uintptr(unsafe.Pointer(ctrl)))
		syscall.SyscallN(ctrl.vtbl.Close, uintptr(unsafe.Pointer(ctrl)))
		syscall.SyscallN(ctrl.vtbl.Release, uintptr(unsafe.Pointer(ctrl)))
		p.settleOpenWaiters(PopoutWindowInfo{}, false, errors.New("独立窗口在就绪前已关闭"))
		if p.isDestroyed() {
			p.releaseCOMCallbacks()
		}
		return
	}

	syscall.SyscallN(ctrl.vtbl.AddRef, uintptr(unsafe.Pointer(ctrl)))
	p.controller = ctrl

	var wv *comWebView
	hr, _, _ := syscall.SyscallN(
		ctrl.vtbl.GetCoreWebView2,
		uintptr(unsafe.Pointer(ctrl)),
		uintptr(unsafe.Pointer(&wv)),
	)
	if int32(hr) < 0 || wv == nil {
		p.failAndDestroyOnUIThread(fmt.Sprintf("获取独立窗口 CoreWebView2 失败（0x%08X）", uint32(hr)))
		return
	}
	// GetCoreWebView2 返回的出参已由 COM 增加引用计数，cleanupOnDestroy 中配对释放一次即可。
	p.webview = wv

	p.configureWebViewSettings()
	p.registerWebViewEvents()
	p.resizeWebView()

	syscall.SyscallN(ctrl.vtbl.PutIsVisible, uintptr(unsafe.Pointer(ctrl)), 1)

	if p.startMaximized {
		procShowWindow.Call(p.hwnd, windows.SW_SHOW)
		procShowWindow.Call(p.hwnd, windows.SW_MAXIMIZE)
	} else {
		procShowWindow.Call(p.hwnd, windows.SW_SHOW)
	}
	procUpdateWindow.Call(p.hwnd)
	procSetForegroundWindow.Call(p.hwnd)
	syscall.SyscallN(ctrl.vtbl.MoveFocus, uintptr(unsafe.Pointer(ctrl)), coreWebView2FocusProgrammatic)

	if urlPtr, err := windows.UTF16PtrFromString(p.targetURL); err == nil {
		syscall.SyscallN(wv.vtbl.Navigate, uintptr(unsafe.Pointer(wv)), uintptr(unsafe.Pointer(urlPtr)))
	} else {
		p.failAndDestroyOnUIThread("构建独立窗口导航地址失败")
		return
	}

	p.mu.Lock()
	p.openedEmitted = true
	p.mu.Unlock()

	info := p.snapshot()
	p.settleOpenWaiters(info, false, nil)
	p.mgr.emitEvent(TopicPopoutOpened, map[string]any{
		"popoutId":      info.PopoutID,
		"windowId":      info.WindowID,
		"hwnd":          info.HWND,
		"kind":          info.Kind,
		"paneId":        info.PaneID,
		"designId":      info.DesignID,
		"revision":      info.DesignRevision,
		"workspacePath": info.WorkspacePath,
		"title":         info.Title,
		"bounds":        info.Bounds,
		"monitor":       info.Bounds.Monitor,
	})
}

func (p *popoutWindow) configureWebViewSettings() {
	if p.webview == nil {
		return
	}
	var settings *comWebViewSettings
	hr, _, _ := syscall.SyscallN(
		p.webview.vtbl.GetSettings,
		uintptr(unsafe.Pointer(p.webview)),
		uintptr(unsafe.Pointer(&settings)),
	)
	if int32(hr) < 0 || settings == nil {
		return
	}
	defer syscall.SyscallN(settings.vtbl.Release, uintptr(unsafe.Pointer(settings)))
	dev := uintptr(0)
	if p.mgr.cfg.debug {
		dev = 1
	}
	syscall.SyscallN(settings.vtbl.PutAreDefaultContextMenusEnabled, uintptr(unsafe.Pointer(settings)), dev)
	syscall.SyscallN(settings.vtbl.PutAreDevToolsEnabled, uintptr(unsafe.Pointer(settings)), dev)
}

func (p *popoutWindow) registerWebViewEvents() {
	if p.webview == nil {
		return
	}
	if hr, _, _ := syscall.SyscallN(
		p.webview.vtbl.AddNavigationCompleted,
		uintptr(unsafe.Pointer(p.webview)),
		uintptr(unsafe.Pointer(p.navHandler)),
		uintptr(unsafe.Pointer(&p.navToken)),
	); int32(hr) >= 0 {
		p.navRegistered = true
	}
	if hr, _, _ := syscall.SyscallN(
		p.webview.vtbl.AddPermissionRequested,
		uintptr(unsafe.Pointer(p.webview)),
		uintptr(unsafe.Pointer(p.permHandler)),
		uintptr(unsafe.Pointer(&p.permToken)),
	); int32(hr) >= 0 {
		p.permRegistered = true
	}
	if hr, _, _ := syscall.SyscallN(
		p.webview.vtbl.AddNewWindowRequested,
		uintptr(unsafe.Pointer(p.webview)),
		uintptr(unsafe.Pointer(p.newWinHandler)),
		uintptr(unsafe.Pointer(&p.newWinToken)),
	); int32(hr) >= 0 {
		p.newWinRegistered = true
	}
	if hr, _, _ := syscall.SyscallN(
		p.webview.vtbl.AddWindowCloseRequested,
		uintptr(unsafe.Pointer(p.webview)),
		uintptr(unsafe.Pointer(p.closeHandler)),
		uintptr(unsafe.Pointer(&p.closeToken)),
	); int32(hr) >= 0 {
		p.closeRegistered = true
	}
	if hr, _, _ := syscall.SyscallN(
		p.webview.vtbl.AddProcessFailed,
		uintptr(unsafe.Pointer(p.webview)),
		uintptr(unsafe.Pointer(p.failHandler)),
		uintptr(unsafe.Pointer(&p.failToken)),
	); int32(hr) >= 0 {
		p.failRegistered = true
	}
}

func (p *popoutWindow) unregisterWebViewEvents() {
	if p.webview == nil {
		return
	}
	if p.navRegistered {
		syscall.SyscallN(p.webview.vtbl.RemoveNavigationCompleted, uintptr(unsafe.Pointer(p.webview)), uintptr(p.navToken))
		p.navRegistered = false
	}
	if p.permRegistered {
		syscall.SyscallN(p.webview.vtbl.RemovePermissionRequested, uintptr(unsafe.Pointer(p.webview)), uintptr(p.permToken))
		p.permRegistered = false
	}
	if p.newWinRegistered {
		syscall.SyscallN(p.webview.vtbl.RemoveNewWindowRequested, uintptr(unsafe.Pointer(p.webview)), uintptr(p.newWinToken))
		p.newWinRegistered = false
	}
	if p.closeRegistered {
		syscall.SyscallN(p.webview.vtbl.RemoveWindowCloseRequested, uintptr(unsafe.Pointer(p.webview)), uintptr(p.closeToken))
		p.closeRegistered = false
	}
	if p.failRegistered {
		syscall.SyscallN(p.webview.vtbl.RemoveProcessFailed, uintptr(unsafe.Pointer(p.webview)), uintptr(p.failToken))
		p.failRegistered = false
	}
}

func (p *popoutWindow) isDestroyed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.destroyed
}

func (p *popoutWindow) resizeWebView() {
	if p.controller == nil || !isValidWindow(p.hwnd) {
		return
	}
	var rc winRect
	if ok, _, _ := procGetClientRect.Call(p.hwnd, uintptr(unsafe.Pointer(&rc))); ok == 0 {
		return
	}
	syscall.SyscallN(
		p.controller.vtbl.PutBounds,
		uintptr(unsafe.Pointer(p.controller)),
		uintptr(unsafe.Pointer(&rc)),
	)
}

func (p *popoutWindow) notifyPositionChanged() {
	if p.controller == nil {
		return
	}
	syscall.SyscallN(
		p.controller.vtbl.NotifyParentWindowPositionChanged,
		uintptr(unsafe.Pointer(p.controller)),
	)
}

func (p *popoutWindow) focusWebView() {
	if p.controller == nil {
		return
	}
	syscall.SyscallN(
		p.controller.vtbl.MoveFocus,
		uintptr(unsafe.Pointer(p.controller)),
		coreWebView2FocusProgrammatic,
	)
}

func (p *popoutWindow) onNavigationCompleted(args *comNavCompletedArgs) {
	if p.isClosingOrDestroyed() || args == nil {
		return
	}
	var isSuccess int32
	syscall.SyscallN(args.vtbl.GetIsSuccess, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&isSuccess)))
	if isSuccess == 0 {
		var webErr uint32
		syscall.SyscallN(args.vtbl.GetWebErrorStatus, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&webErr)))
		p.failAndDestroyOnUIThread(fmt.Sprintf("独立窗口页面加载失败（错误码 %d）", webErr))
		return
	}
	p.mu.Lock()
	p.navReady = true
	p.mu.Unlock()
	info := p.snapshot()
	p.mgr.emitEvent(TopicPopoutReady, map[string]any{
		"popoutId": info.PopoutID,
		"windowId": info.WindowID,
		"paneId":   info.PaneID,
		"designId": info.DesignID,
		"stage":    "loaded",
		"ready":    info.Ready,
		"navReady": info.NavReady,
		"appReady": info.AppReady,
		"bounds":   info.Bounds,
		"monitor":  info.Bounds.Monitor,
	})
}

func (p *popoutWindow) failAndDestroyOnUIThread(msg string) {
	p.mu.Lock()
	if p.destroyed {
		p.mu.Unlock()
		return
	}
	alreadyFailed := p.failedEmitted
	p.failedEmitted = true
	p.closing = true
	if p.closeReason == "" {
		p.closeReason = "failed"
	}
	p.mu.Unlock()

	if !alreadyFailed {
		p.mgr.emitEvent(TopicPopoutFailed, map[string]any{
			"popoutId": p.popoutID,
			"windowId": p.windowID,
			"paneId":   p.paneID,
			"designId": p.designID,
			"message":  msg,
		})
	}
	p.settleOpenWaiters(PopoutWindowInfo{}, false, errors.New(msg))
	if p.hwnd != 0 && isValidWindow(p.hwnd) {
		procDestroyWindow.Call(p.hwnd)
	} else {
		p.cleanupOnDestroy()
	}
}

func (p *popoutWindow) abortCreationOnUIThread(msg string) {
	p.failAndDestroyOnUIThread(msg)
}

func (p *popoutWindow) cleanupOnDestroy() {
	p.mu.Lock()
	if p.destroyed {
		p.mu.Unlock()
		return
	}
	p.destroyed = true
	p.closing = true
	reason := p.closeReason
	if reason == "" {
		reason = "user"
	}
	opened := p.openedEmitted
	failed := p.failedEmitted
	lastNorm := p.lastNormal
	p.mu.Unlock()

	hwnd := p.hwnd
	if hwnd != 0 {
		unregisterPopoutByHWND(hwnd)
	}
	p.mgr.unregister(p)

	if p.webview != nil {
		p.unregisterWebViewEvents()
		syscall.SyscallN(p.webview.vtbl.Release, uintptr(unsafe.Pointer(p.webview)))
		p.webview = nil
	}
	if p.controller != nil {
		syscall.SyscallN(p.controller.vtbl.Close, uintptr(unsafe.Pointer(p.controller)))
		syscall.SyscallN(p.controller.vtbl.Release, uintptr(unsafe.Pointer(p.controller)))
		p.controller = nil
	}
	if p.cleanupIcon != nil {
		p.cleanupIcon()
		p.cleanupIcon = nil
	}
	// 若 CreateCoreWebView2Controller 仍在异步在途，延迟到 onControllerCreated 回调落地后再
	// 注销 comID 与 Unpin，确保迟到的 controller 能被正确 Close/Release 且不发生 UAF。
	if !p.ctrlPending {
		p.releaseCOMCallbacks()
	}
	p.hwnd = 0

	if !opened && !failed {
		p.settleOpenWaiters(PopoutWindowInfo{}, false, errors.New("独立窗口创建已取消"))
		p.mgr.emitEvent(TopicPopoutFailed, map[string]any{
			"popoutId": p.popoutID,
			"windowId": p.windowID,
			"paneId":   p.paneID,
			"designId": p.designID,
			"message":  "独立窗口在就绪前已关闭",
		})
		return
	}

	if opened {
		mon, ok := monitorForRect(lastNorm, monitorDefaultToNearest)
		if !ok {
			mon, _ = primaryMonitor(listMonitors())
		}
		p.mgr.emitEvent(TopicPopoutClosed, map[string]any{
			"popoutId":      p.popoutID,
			"windowId":      p.windowID,
			"paneId":        p.paneID,
			"designId":      p.designID,
			"workspacePath": p.workspacePath,
			"reason":        reason,
			"bounds": WindowBoundsState{
				NormalRect: lastNorm,
				Monitor:    mon,
			},
			"monitor": mon,
		})
	}
}

func (p *popoutWindow) subscribeOpenWaiter() chan popoutOpenOutcome {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.openSettled {
		return nil
	}
	ch := make(chan popoutOpenOutcome, 1)
	p.openWaiters = append(p.openWaiters, ch)
	return ch
}

func (p *popoutWindow) settleOpenWaiters(info PopoutWindowInfo, migrated bool, err error) {
	p.mu.Lock()
	if p.openSettled {
		p.mu.Unlock()
		return
	}
	p.openSettled = true
	waiters := p.openWaiters
	p.openWaiters = nil
	p.mu.Unlock()

	for _, ch := range waiters {
		ch <- popoutOpenOutcome{info: info, migrated: migrated, err: err}
	}
}

func (p *popoutWindow) isClosingOrDestroyed() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.closing || p.destroyed
}

func (p *popoutWindow) isOpened() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.openedEmitted && !p.closing && !p.destroyed
}

func (p *popoutWindow) recordNormalIfRestored() bool {
	if p.hwnd == 0 || isWindowMinimized(p.hwnd) || isWindowMaximized(p.hwnd) {
		return false
	}
	rc, ok := getWindowRect(p.hwnd)
	if !ok || isMinimizedSentinel(rc) {
		return false
	}
	p.mu.Lock()
	changed := p.lastNormal != rc
	p.lastNormal = rc
	p.mu.Unlock()
	return changed
}

func (p *popoutWindow) snapshot() PopoutWindowInfo {
	p.mu.Lock()
	lastNorm := p.lastNormal
	navReady := p.navReady
	appReady := p.appReady
	title := p.title
	paneProps := p.paneProps
	hwnd := p.hwnd
	p.mu.Unlock()

	var bounds WindowBoundsState
	if hwnd != 0 && isValidWindow(hwnd) {
		var updated WindowRect
		bounds, updated = readWindowBoundsState(hwnd, lastNorm)
		if !isMinimizedSentinel(updated) {
			p.mu.Lock()
			p.lastNormal = updated
			p.mu.Unlock()
		}
	} else {
		mon, _ := monitorForRect(lastNorm, monitorDefaultToNearest)
		bounds = WindowBoundsState{NormalRect: lastNorm, Monitor: mon}
	}

	return PopoutWindowInfo{
		PopoutID:       p.popoutID,
		WindowID:       p.windowID,
		HWND:           uint64(hwnd),
		Kind:           p.kind,
		PaneID:         p.paneID,
		DesignID:       p.designID,
		DesignRevision: p.designRevision,
		PaneProps:      paneProps,
		WorkspacePath:  p.workspacePath,
		Title:          title,
		NavReady:       navReady,
		AppReady:       appReady,
		Ready:          navReady || appReady,
		Bounds:         bounds,
	}
}

func (p *popoutWindow) emitBounds(reason string) {
	p.mu.Lock()
	opened := p.openedEmitted
	destroyed := p.destroyed
	p.mu.Unlock()
	if !opened || destroyed {
		return
	}
	info := p.snapshot()
	p.mgr.emitEvent(TopicPopoutBounds, map[string]any{
		"popoutId": info.PopoutID,
		"windowId": info.WindowID,
		"paneId":   info.PaneID,
		"designId": info.DesignID,
		"reason":   reason,
		"bounds":   info.Bounds,
		"monitor":  info.Bounds.Monitor,
	})
}

func (pm *popoutManager) unregister(p *popoutWindow) {
	pm.mu.Lock()
	if cur, ok := pm.byPopoutID[p.popoutID]; ok && cur == p {
		delete(pm.byPopoutID, p.popoutID)
	}
	if cur, ok := pm.byWindowID[p.windowID]; ok && cur == p {
		delete(pm.byWindowID, p.windowID)
	}
	pm.mu.Unlock()
}

func (pm *popoutManager) lookup(popoutID, windowID string) (*popoutWindow, bool) {
	pm.mu.Lock()
	defer pm.mu.Unlock()
	if windowID != "" {
		if p, ok := pm.byWindowID[windowID]; ok && !p.isClosingOrDestroyed() {
			return p, true
		}
	}
	if popoutID != "" {
		if p, ok := pm.byPopoutID[popoutID]; ok && !p.isClosingOrDestroyed() {
			return p, true
		}
	}
	return nil, false
}

func (pm *popoutManager) lookupByWindowID(windowID string) (PopoutWindowInfo, bool) {
	p, ok := pm.lookup("", strings.TrimSpace(windowID))
	if !ok {
		return PopoutWindowInfo{}, false
	}
	return p.snapshot(), true
}

func (pm *popoutManager) lookupByPopoutID(popoutID string) (PopoutWindowInfo, bool) {
	p, ok := pm.lookup(strings.TrimSpace(popoutID), "")
	if !ok {
		return PopoutWindowInfo{}, false
	}
	return p.snapshot(), true
}

func (pm *popoutManager) lookupByPopoutOrWindow(popoutID, windowID string) (PopoutWindowInfo, bool) {
	p, ok := pm.lookup(strings.TrimSpace(popoutID), strings.TrimSpace(windowID))
	if !ok {
		return PopoutWindowInfo{}, false
	}
	return p.snapshot(), true
}

func (pm *popoutManager) list() []PopoutWindowInfo {
	pm.mu.Lock()
	items := make([]*popoutWindow, 0, len(pm.byPopoutID))
	for _, p := range pm.byPopoutID {
		if !p.isClosingOrDestroyed() {
			items = append(items, p)
		}
	}
	pm.mu.Unlock()

	out := make([]PopoutWindowInfo, 0, len(items))
	for _, p := range items {
		out = append(out, p.snapshot())
	}
	return out
}

func (pm *popoutManager) focusWindowOnUIThread(p *popoutWindow, forceRestore bool) {
	if p == nil || !isValidWindow(p.hwnd) {
		return
	}
	p.mu.Lock()
	lastNorm := p.lastNormal
	p.mu.Unlock()
	owner := pm.cfg.bridge.owner.Load()

	if isWindowMinimized(p.hwnd) {
		safeNorm, changed := ensureLiveWindowVisible(p.hwnd, owner, minPopoutWidth, minPopoutHeight, defaultPopoutWidth, defaultPopoutHeight, lastNorm)
		if changed {
			p.mu.Lock()
			p.lastNormal = safeNorm
			p.mu.Unlock()
		}
		procShowWindow.Call(p.hwnd, windows.SW_RESTORE)
		if changed && !isWindowMaximized(p.hwnd) {
			setWindowRectPos(p.hwnd, safeNorm, swpNoZOrder|swpShowWindow|swpFrameChanged)
		}
	} else if forceRestore && isWindowMaximized(p.hwnd) {
		safeNorm, changed := ensureLiveWindowVisible(p.hwnd, owner, minPopoutWidth, minPopoutHeight, defaultPopoutWidth, defaultPopoutHeight, lastNorm)
		procShowWindow.Call(p.hwnd, windows.SW_RESTORE)
		if changed {
			p.mu.Lock()
			p.lastNormal = safeNorm
			p.mu.Unlock()
			setWindowRectPos(p.hwnd, safeNorm, swpNoZOrder|swpShowWindow|swpFrameChanged)
		}
	} else {
		safeNorm, changed := ensureLiveWindowVisible(p.hwnd, owner, minPopoutWidth, minPopoutHeight, defaultPopoutWidth, defaultPopoutHeight, lastNorm)
		if changed {
			p.mu.Lock()
			p.lastNormal = safeNorm
			p.mu.Unlock()
		}
		procShowWindow.Call(p.hwnd, windows.SW_SHOW)
	}
	procSetForegroundWindow.Call(p.hwnd)
	p.focusWebView()
	p.emitBounds("focus")
}

func (pm *popoutManager) focusHWND(ctx context.Context, hwnd uintptr) error {
	return pm.dispatchUI(ctx, func() {
		if !isValidWindow(hwnd) {
			return
		}
		if isWindowMinimized(hwnd) {
			procShowWindow.Call(hwnd, windows.SW_RESTORE)
		} else {
			procShowWindow.Call(hwnd, windows.SW_SHOW)
		}
		procSetForegroundWindow.Call(hwnd)
	})
}

func (pm *popoutManager) markReady(ctx context.Context, popoutID, windowID string, ok bool, errMsg string) (PopoutWindowInfo, int, error) {
	p, found := pm.lookup(popoutID, windowID)
	if !found {
		return PopoutWindowInfo{}, http.StatusNotFound, errors.New("未找到对应独立窗口")
	}
	if !ok {
		msg := strings.TrimSpace(errMsg)
		if msg == "" {
			msg = "独立窗口内容初始化失败"
		}
		_ = pm.dispatchUI(ctx, func() {
			p.failAndDestroyOnUIThread(msg)
		})
		return PopoutWindowInfo{}, http.StatusOK, nil
	}
	p.mu.Lock()
	p.appReady = true
	p.mu.Unlock()
	info := p.snapshot()
	pm.emitEvent(TopicPopoutReady, map[string]any{
		"popoutId": info.PopoutID,
		"windowId": info.WindowID,
		"paneId":   info.PaneID,
		"designId": info.DesignID,
		"stage":    "ready",
		"ready":    info.Ready,
		"navReady": info.NavReady,
		"appReady": info.AppReady,
		"bounds":   info.Bounds,
		"monitor":  info.Bounds.Monitor,
	})
	return info, http.StatusOK, nil
}

func (pm *popoutManager) control(ctx context.Context, popoutID, windowID, action string) (PopoutWindowInfo, int, error) {
	p, found := pm.lookup(popoutID, windowID)
	if !found {
		return PopoutWindowInfo{}, http.StatusNotFound, errors.New("未找到对应独立窗口")
	}
	action = strings.ToLower(strings.TrimSpace(action))
	if action == "" || action == "state" {
		return p.snapshot(), http.StatusOK, nil
	}
	var opErr error
	var snap PopoutWindowInfo
	err := pm.dispatchUI(ctx, func() {
		if !isValidWindow(p.hwnd) {
			opErr = errors.New("独立窗口已关闭")
			return
		}
		switch action {
		case "drag":
			dragWindow(p.hwnd)
		case "minimize":
			p.recordNormalIfRestored()
			procShowWindow.Call(p.hwnd, windows.SW_MINIMIZE)
			p.emitBounds("minimize")
		case "maximize":
			p.recordNormalIfRestored()
			procShowWindow.Call(p.hwnd, windows.SW_MAXIMIZE)
			p.emitBounds("maximize")
		case "restore":
			pm.focusWindowOnUIThread(p, true)
		case "toggle":
			if isWindowMaximized(p.hwnd) || isWindowMinimized(p.hwnd) {
				pm.focusWindowOnUIThread(p, true)
			} else {
				p.recordNormalIfRestored()
				procShowWindow.Call(p.hwnd, windows.SW_MAXIMIZE)
				p.emitBounds("maximize")
			}
		case "focus":
			pm.focusWindowOnUIThread(p, false)
		case "close":
			snap = p.snapshot()
			p.mu.Lock()
			if p.closeReason == "" {
				p.closeReason = "api"
			}
			p.mu.Unlock()
			postFrameMessage.Call(p.hwnd, wmClose, 0, 0)
			return
		default:
			opErr = errors.New("未知独立窗口操作")
			return
		}
		snap = p.snapshot()
	})
	if err != nil {
		return PopoutWindowInfo{}, http.StatusConflict, err
	}
	if opErr != nil {
		return PopoutWindowInfo{}, http.StatusBadRequest, opErr
	}
	return snap, http.StatusOK, nil
}

func (pm *popoutManager) setBounds(ctx context.Context, popoutID, windowID string, input PopoutBoundsInput) (PopoutWindowInfo, bool, int, error) {
	p, found := pm.lookup(popoutID, windowID)
	if !found {
		return PopoutWindowInfo{}, false, http.StatusNotFound, errors.New("未找到对应独立窗口")
	}
	var snap PopoutWindowInfo
	var migrated bool
	err := pm.dispatchUI(ctx, func() {
		if !isValidWindow(p.hwnd) {
			return
		}
		p.mu.Lock()
		base := p.lastNormal
		p.mu.Unlock()

		desired := mergeBoundsInput(base, input)
		owner := pm.cfg.bridge.owner.Load()
		safe, _, didMigrate := resolveSafeWindowRect(
			&desired,
			strings.TrimSpace(input.MonitorID),
			owner,
			minPopoutWidth,
			minPopoutHeight,
			defaultPopoutWidth,
			defaultPopoutHeight,
		)
		migrated = didMigrate

		p.mu.Lock()
		p.lastNormal = safe
		p.mu.Unlock()

		if isWindowMinimized(p.hwnd) || isWindowMaximized(p.hwnd) {
			procShowWindow.Call(p.hwnd, windows.SW_RESTORE)
		}
		setWindowRectPos(p.hwnd, safe, swpNoZOrder|swpNoActivate|swpFrameChanged)
		if input.Maximized != nil && *input.Maximized {
			procShowWindow.Call(p.hwnd, windows.SW_MAXIMIZE)
		}
		p.resizeWebView()
		p.notifyPositionChanged()
		p.emitBounds("restore")
		snap = p.snapshot()
	})
	if err != nil {
		return PopoutWindowInfo{}, false, http.StatusConflict, err
	}
	return snap, migrated, http.StatusOK, nil
}

func (pm *popoutManager) setTitle(ctx context.Context, popoutID, windowID, title string) (bool, error) {
	p, found := pm.lookup(popoutID, windowID)
	if !found {
		return false, nil
	}
	title = sanitizeWindowTitle(title, p.title)
	err := pm.dispatchUI(ctx, func() {
		if !isValidWindow(p.hwnd) {
			return
		}
		p.mu.Lock()
		p.title = title
		p.mu.Unlock()
		if titlePtr, err := windows.UTF16PtrFromString(title); err == nil {
			procSetWindowTextW.Call(p.hwnd, uintptr(unsafe.Pointer(titlePtr)))
		}
	})
	return true, err
}

func (pm *popoutManager) dock(ctx context.Context, popoutID, windowID string) (PopoutWindowInfo, int, error) {
	return pm.closeWithReason(ctx, popoutID, windowID, "dock", true)
}

func (pm *popoutManager) close(ctx context.Context, popoutID, windowID, reason string) (PopoutWindowInfo, int, error) {
	if strings.TrimSpace(reason) == "" {
		reason = "api"
	}
	return pm.closeWithReason(ctx, popoutID, windowID, reason, false)
}

func (pm *popoutManager) closeWithReason(ctx context.Context, popoutID, windowID, reason string, focusMain bool) (PopoutWindowInfo, int, error) {
	p, found := pm.lookup(popoutID, windowID)
	if !found {
		return PopoutWindowInfo{}, http.StatusNotFound, errors.New("未找到对应独立窗口")
	}
	var snap PopoutWindowInfo
	err := pm.dispatchUI(ctx, func() {
		snap = p.snapshot()
		p.mu.Lock()
		p.closeReason = reason
		p.closing = true
		p.mu.Unlock()
		if p.hwnd != 0 && isValidWindow(p.hwnd) {
			procDestroyWindow.Call(p.hwnd)
		} else {
			p.cleanupOnDestroy()
		}
		if focusMain {
			owner := pm.cfg.bridge.owner.Load()
			if owner != 0 && isValidWindow(owner) {
				if isWindowMinimized(owner) {
					procShowWindow.Call(owner, windows.SW_RESTORE)
				} else {
					procShowWindow.Call(owner, windows.SW_SHOW)
				}
				procSetForegroundWindow.Call(owner)
			}
		}
	})
	if err != nil {
		return PopoutWindowInfo{}, http.StatusConflict, err
	}
	return snap, http.StatusOK, nil
}

func (pm *popoutManager) handleDisplayChange() {
	pm.mu.Lock()
	items := make([]*popoutWindow, 0, len(pm.byPopoutID))
	for _, p := range pm.byPopoutID {
		if !p.isClosingOrDestroyed() {
			items = append(items, p)
		}
	}
	pm.mu.Unlock()

	owner := pm.cfg.bridge.owner.Load()
	for _, p := range items {
		if !isValidWindow(p.hwnd) {
			continue
		}
		p.mu.Lock()
		lastNorm := p.lastNormal
		p.mu.Unlock()
		updated, changed := ensureLiveWindowVisible(
			p.hwnd,
			owner,
			minPopoutWidth,
			minPopoutHeight,
			defaultPopoutWidth,
			defaultPopoutHeight,
			lastNorm,
		)
		if changed {
			p.mu.Lock()
			p.lastNormal = updated
			p.mu.Unlock()
			p.resizeWebView()
			p.notifyPositionChanged()
			p.emitBounds("display")
		}
	}
	pm.broadcastDisplayState("display_change")
}

func (pm *popoutManager) broadcastDisplayState(reason string) {
	if pm == nil || pm.cfg.bridge == nil {
		return
	}
	monitors := listMonitors()
	payload := map[string]any{
		"reason":   reason,
		"monitors": monitors,
		"popouts":  pm.list(),
	}
	if owner := pm.cfg.bridge.owner.Load(); owner != 0 {
		if st := lookupMainFrame(owner); st != nil {
			payload["main"] = st.snapshotBounds()
		}
	}
	pm.emitEvent(TopicWindowDisplayChanged, payload)
}

func (pm *popoutManager) closeWorkspacePopouts(ctx context.Context, workspace string, reason string) {
	pm.mu.Lock()
	var targets []*popoutWindow
	for _, p := range pm.byPopoutID {
		if !p.isClosingOrDestroyed() && !strings.EqualFold(p.workspacePath, workspace) {
			targets = append(targets, p)
		}
	}
	pm.mu.Unlock()
	if len(targets) == 0 {
		return
	}
	_ = pm.dispatchUI(ctx, func() {
		for _, p := range targets {
			p.mu.Lock()
			p.closeReason = reason
			p.closing = true
			p.mu.Unlock()
			if p.hwnd != 0 && isValidWindow(p.hwnd) {
				procDestroyWindow.Call(p.hwnd)
			} else {
				p.cleanupOnDestroy()
			}
		}
	})
}

func (pm *popoutManager) closeAllOnUIThread(reason string) {
	if pm == nil {
		return
	}
	pm.mu.Lock()
	pm.closed = true
	items := make([]*popoutWindow, 0, len(pm.byPopoutID))
	for _, p := range pm.byPopoutID {
		items = append(items, p)
	}
	env := pm.env
	pm.env = nil
	envID := pm.envHandlerID
	pm.envHandlerID = 0
	pm.envHandler = nil
	pm.envWaiters = nil
	pm.mu.Unlock()

	for _, p := range items {
		p.mu.Lock()
		p.closeReason = reason
		p.closing = true
		p.mu.Unlock()
		if p.hwnd != 0 && isValidWindow(p.hwnd) {
			procDestroyWindow.Call(p.hwnd)
		} else {
			p.cleanupOnDestroy()
		}
	}
	if env != nil {
		syscall.SyscallN(env.vtbl.Release, uintptr(unsafe.Pointer(env)))
	}
	if envID != 0 {
		unregisterEnvOwner(envID)
	}
	pm.envPinner.Unpin()
}

func (pm *popoutManager) emitEvent(topic string, payload any) {
	if pm == nil || pm.cfg.bridge == nil {
		return
	}
	pm.cfg.bridge.Broadcast(api.Event{
		Topic: topic,
		Data:  mustRawJSON(payload),
	})
}

//go:nocheckptr
func popoutWndProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	p := lookupPopoutByHWND(hwnd)
	switch msg {
	case wmNCCalcSize:
		return applyFrameNCCalcSize(hwnd, msg, wParam, lParam, callDefWindowProc)
	case wmGetMinMaxInfo:
		return applyFrameMinMaxInfo(hwnd, msg, wParam, lParam, minPopoutWidth, minPopoutHeight, callDefWindowProc)
	case wmNcLButtonDown:
		procSetFocus.Call(hwnd)
		res, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
		return res
	case wmActivate:
		if p != nil && (wParam&0xFFFF) != 0 {
			p.focusWebView()
		}
		return 0
	case wmDPIChanged:
		applyFrameDPIChanged(hwnd, lParam)
		if p != nil {
			p.resizeWebView()
			p.notifyPositionChanged()
			p.recordNormalIfRestored()
			p.emitBounds("dpi")
		}
		return 0
	case wmDisplayChange:
		if p != nil && p.mgr != nil {
			owner := p.mgr.cfg.bridge.owner.Load()
			p.mu.Lock()
			lastNorm := p.lastNormal
			p.mu.Unlock()
			updated, changed := ensureLiveWindowVisible(
				hwnd,
				owner,
				minPopoutWidth,
				minPopoutHeight,
				defaultPopoutWidth,
				defaultPopoutHeight,
				lastNorm,
			)
			if changed {
				p.mu.Lock()
				p.lastNormal = updated
				p.mu.Unlock()
				p.resizeWebView()
				p.notifyPositionChanged()
				p.emitBounds("display")
			}
		}
	case wmMove:
		if p != nil {
			p.notifyPositionChanged()
			p.recordNormalIfRestored()
		}
		return 0
	case wmSize:
		if p != nil {
			p.resizeWebView()
			if wParam == sizeMinimized {
				p.emitBounds("minimize")
			} else if wParam == sizeMaximized {
				p.emitBounds("maximize")
			} else {
				p.recordNormalIfRestored()
				p.emitBounds("resize")
			}
		}
		return 0
	case wmExitSizeMove:
		if p != nil {
			if p.recordNormalIfRestored() {
				p.emitBounds("move")
			}
		}
		return 0
	case wmClose:
		if p != nil {
			p.mu.Lock()
			if p.closeReason == "" {
				p.closeReason = "user"
			}
			p.closing = true
			p.mu.Unlock()
		}
		procDestroyWindow.Call(hwnd)
		return 0
	case wmDestroy:
		if p != nil {
			p.cleanupOnDestroy()
		}
		// 严禁在此调用 PostQuitMessage：子窗关闭不能停止主实例消息循环。
		return 0
	}
	return callDefWindowProc(hwnd, msg, wParam, lParam)
}

func callDefWindowProc(hwnd, msg, wParam, lParam uintptr) uintptr {
	res, _, _ := procDefWindowProcW.Call(hwnd, msg, wParam, lParam)
	return res
}

func onEnvCompleted(this *comCallbackObject, res uintptr, env *comWebViewEnv) uintptr {
	pm := lookupEnvOwner(this.id)
	if pm == nil {
		return 0
	}
	if int32(res) < 0 || env == nil {
		pm.failPendingEnvWaiters(fmt.Errorf("初始化独立窗口 WebView2 环境失败（0x%08X）", uint32(res)))
		return 0
	}
	syscall.SyscallN(env.vtbl.AddRef, uintptr(unsafe.Pointer(env)))
	pm.mu.Lock()
	if pm.closed {
		pm.mu.Unlock()
		syscall.SyscallN(env.vtbl.Release, uintptr(unsafe.Pointer(env)))
		pm.failPendingEnvWaiters(errors.New("桌面宿主正在退出"))
		return 0
	}
	pm.env = env
	pm.envInitializing = false
	waiters := pm.envWaiters
	pm.envWaiters = nil
	pm.mu.Unlock()

	for _, p := range waiters {
		p.onEnvReady(env)
	}
	return 0
}

func onControllerCompleted(this *comCallbackObject, res uintptr, ctrl *comWebViewController) uintptr {
	p := lookupWinOwner(this.id)
	if p != nil {
		p.onControllerCreated(res, ctrl)
	}
	return 0
}

func onNavigationCompleted(this *comCallbackObject, _ *comWebView, args *comNavCompletedArgs) uintptr {
	p := lookupWinOwner(this.id)
	if p != nil {
		p.onNavigationCompleted(args)
	}
	return 0
}

func onPermissionRequested(_ *comCallbackObject, _ *comWebView, args *comPermissionArgs) uintptr {
	if args == nil {
		return 0
	}
	var kind uint32
	syscall.SyscallN(args.vtbl.GetPermissionKind, uintptr(unsafe.Pointer(args)), uintptr(unsafe.Pointer(&kind)))
	if kind == coreWebView2PermClipboardRead {
		syscall.SyscallN(args.vtbl.PutState, uintptr(unsafe.Pointer(args)), 1) // COREWEBVIEW2_PERMISSION_STATE_ALLOW
	}
	return 0
}

func onNewWindowRequested(_ *comCallbackObject, _ *comWebView, args *comNewWindowArgs) uintptr {
	if args != nil {
		syscall.SyscallN(args.vtbl.PutHandled, uintptr(unsafe.Pointer(args)), 1)
	}
	return 0
}

func onWindowCloseRequested(this *comCallbackObject, _ *comWebView, _ uintptr) uintptr {
	p := lookupWinOwner(this.id)
	if p != nil && p.hwnd != 0 && isValidWindow(p.hwnd) {
		postFrameMessage.Call(p.hwnd, wmClose, 0, 0)
	}
	return 0
}

func onProcessFailed(this *comCallbackObject, _ *comWebView, _ uintptr) uintptr {
	p := lookupWinOwner(this.id)
	if p != nil {
		p.failAndDestroyOnUIThread("独立窗口 WebView2 进程异常退出")
	}
	return 0
}

func registerPopoutByHWND(hwnd uintptr, p *popoutWindow) {
	popoutByHWNDMu.Lock()
	popoutByHWND[hwnd] = p
	popoutByHWNDMu.Unlock()
}

func unregisterPopoutByHWND(hwnd uintptr) {
	popoutByHWNDMu.Lock()
	delete(popoutByHWND, hwnd)
	popoutByHWNDMu.Unlock()
}

func lookupPopoutByHWND(hwnd uintptr) *popoutWindow {
	popoutByHWNDMu.RLock()
	p := popoutByHWND[hwnd]
	popoutByHWNDMu.RUnlock()
	return p
}

func registerEnvOwner(pm *popoutManager) uintptr {
	comHandlerMu.Lock()
	comHandlerSeq++
	id := comHandlerSeq
	comEnvOwners[id] = pm
	comHandlerMu.Unlock()
	return id
}

func lookupEnvOwner(id uintptr) *popoutManager {
	comHandlerMu.RLock()
	pm := comEnvOwners[id]
	comHandlerMu.RUnlock()
	return pm
}

func unregisterEnvOwner(id uintptr) {
	comHandlerMu.Lock()
	delete(comEnvOwners, id)
	comHandlerMu.Unlock()
}

func registerWinOwner(p *popoutWindow) uintptr {
	comHandlerMu.Lock()
	comHandlerSeq++
	id := comHandlerSeq
	comWinOwners[id] = p
	comHandlerMu.Unlock()
	return id
}

func lookupWinOwner(id uintptr) *popoutWindow {
	comHandlerMu.RLock()
	p := comWinOwners[id]
	comHandlerMu.RUnlock()
	return p
}

func unregisterWinOwner(id uintptr) {
	comHandlerMu.Lock()
	delete(comWinOwners, id)
	comHandlerMu.Unlock()
}

type popoutURLParams struct {
	popoutID string
	windowID string
	paneID   string
	kind     string
	designID string
	revision int
	paneProps map[string]string
}

func buildPopoutTargetURL(bridgeURL, token, devURL string, p popoutURLParams) (string, error) {
	base, err := buildTargetURL(bridgeURL, token, devURL)
	if err != nil {
		return "", err
	}
	u, err := url.Parse(base)
	if err != nil {
		return "", err
	}
	q := u.Query()
	q.Set("popout", "1")
	q.Set("popoutId", p.popoutID)
	q.Set("windowId", p.windowID)
	q.Set("paneId", p.paneID)
	q.Set("kind", p.kind)
	if p.designID != "" {
		q.Set("designId", p.designID)
	}
	if p.revision > 0 {
		q.Set("revision", strconv.Itoa(p.revision))
	}
	if len(p.paneProps) > 0 {
		encoded, err := json.Marshal(p.paneProps)
		if err != nil {
			return "", fmt.Errorf("编码窗格参数失败: %w", err)
		}
		q.Set("paneProps", string(encoded))
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func rectFromBoundsInput(in *PopoutBoundsInput) *WindowRect {
	if in == nil || in.X == nil || in.Y == nil || in.Width == nil || in.Height == nil {
		return nil
	}
	return &WindowRect{
		X:      *in.X,
		Y:      *in.Y,
		Width:  *in.Width,
		Height: *in.Height,
	}
}

func mergeBoundsInput(base WindowRect, in PopoutBoundsInput) WindowRect {
	out := base
	if in.X != nil {
		out.X = *in.X
	}
	if in.Y != nil {
		out.Y = *in.Y
	}
	if in.Width != nil {
		out.Width = *in.Width
	}
	if in.Height != nil {
		out.Height = *in.Height
	}
	return out
}

func isSafePopoutToken(id string) bool {
	if len(id) == 0 || len(id) > 128 || strings.Contains(id, "..") {
		return false
	}
	for i := 0; i < len(id); i++ {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == ':' || c == '.'
		if !ok {
			return false
		}
	}
	return true
}

func sanitizeWindowTitle(raw, fallback string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return fallback
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	for _, r := range trimmed {
		if r < 0x20 || r == 0x7f {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" {
		return fallback
	}
	return out
}
