package desktop

import (
	"errors"
	"fmt"
	"net/http"
	"runtime"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (b *bridge) handleFolder(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, 405, 405, "method not allowed")
		return
	}
	if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
		writeJSONError(w, 401, 401, "unauthorized")
		return
	}
	// 多个页面可以连接同一宿主，不能让两个模态框同时接管父窗口。
	owner := b.owner.Load()
	if owner == 0 || !b.picking.CompareAndSwap(false, true) {
		writeJSONError(w, 409, 409, "窗口忙，请先关闭已打开的文件夹选择框")
		return
	}
	defer b.picking.Store(false)
	path, err := chooseFolder(owner)
	if err != nil {
		writeJSONError(w, 500, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]string{"path": path})
}

// Windows 公共文件对话框的虚表槽位按 shobjidl_core.h 的继承顺序排列，包含 IUnknown 的前三项。
const (
	release        = 2
	show           = 3
	setOptions     = 9
	getResult      = 20
	getDisplayName = 5
)

type shellObject struct{ methods *[21]uintptr }

func (o *shellObject) free() {
	syscall.SyscallN(o.methods[release], uintptr(unsafe.Pointer(o)))
}

func chooseFolder(owner uintptr) (string, error) {
	// 对话框需要 STA，创建、显示和释放 COM 对象必须在同一线程。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const apartmentThreaded = 2
	// CoInitializeEx 在当前线程已初始化时返回 S_FALSE，仍须配对释放。
	if err := windows.CoInitializeEx(0, apartmentThreaded); err != nil && !errors.Is(err, syscall.Errno(1)) {
		return "", err
	}
	defer windows.CoUninitialize()

	class, _ := windows.GUIDFromString("{DC1C5A9C-E88A-4DDE-A5A1-60F82A20AEF7}")
	iid, _ := windows.GUIDFromString("{D57C7288-D4AD-4768-BE02-9D969532D960}")
	ole := windows.NewLazySystemDLL("ole32.dll")
	var dialog *shellObject
	const inProcessServer = 1
	hr, _, _ := ole.NewProc("CoCreateInstance").Call(uintptr(unsafe.Pointer(&class)), 0, inProcessServer, uintptr(unsafe.Pointer(&iid)), uintptr(unsafe.Pointer(&dialog)))
	if int32(hr) < 0 {
		return "", fmt.Errorf("无法创建文件夹选择框（0x%08X）", uint32(hr))
	}
	defer dialog.free()
	const (
		pickFolders     = 0x20
		forceFileSystem = 0x40
		pathMustExist   = 0x800
		noChangeDir     = 0x8
		cancelled       = 0x800704C7
		fileSystemPath  = 0x80058000
	)
	hr, _, _ = syscall.SyscallN(dialog.methods[setOptions], uintptr(unsafe.Pointer(dialog)), pickFolders|forceFileSystem|pathMustExist|noChangeDir)
	if int32(hr) < 0 {
		return "", fmt.Errorf("无法设置文件夹选择模式（0x%08X）", uint32(hr))
	}
	hr, _, _ = syscall.SyscallN(dialog.methods[show], uintptr(unsafe.Pointer(dialog)), owner)
	if uint32(hr) == cancelled {
		return "", nil
	}
	if int32(hr) < 0 {
		return "", fmt.Errorf("无法显示文件夹选择框（0x%08X）", uint32(hr))
	}
	var item *shellObject
	hr, _, _ = syscall.SyscallN(dialog.methods[getResult], uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&item)))
	if int32(hr) < 0 {
		return "", fmt.Errorf("无法获取所选文件夹（0x%08X）", uint32(hr))
	}
	defer item.free()
	var path *uint16
	hr, _, _ = syscall.SyscallN(item.methods[getDisplayName], uintptr(unsafe.Pointer(item)), fileSystemPath, uintptr(unsafe.Pointer(&path)))
	if int32(hr) < 0 {
		return "", fmt.Errorf("无法读取文件夹路径（0x%08X）", uint32(hr))
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(path))
	return windows.UTF16PtrToString(path), nil
}
