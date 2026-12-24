package desktop

import (
	"net/http"
	"runtime"
	"unsafe"

	"golang.org/x/sys/windows"
)

func (b *bridge) handleClipboardFiles(w http.ResponseWriter, r *http.Request) {
	if b.applyCORS(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeJSONError(w, http.StatusMethodNotAllowed, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !b.verifyToken(r.Header.Get(tokenHeaderName)) {
		writeJSONError(w, http.StatusUnauthorized, http.StatusUnauthorized, "unauthorized")
		return
	}
	files, err := clipboardFiles()
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, http.StatusInternalServerError, "无法读取剪贴板文件路径")
		return
	}
	writeJSON(w, http.StatusOK, files)
}

func clipboardFiles() ([]string, error) {
	user := windows.NewLazySystemDLL("user32.dll")
	query := windows.NewLazySystemDLL("shell32.dll").NewProc("DragQueryFileW")
	// Windows 要求打开和关闭剪贴板使用同一个线程。
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	if ok, _, err := user.NewProc("OpenClipboard").Call(0); ok == 0 {
		return nil, err
	}
	defer user.NewProc("CloseClipboard").Call()
	// 资源管理器复制的文件使用 CF_HDROP，截图只有位图数据。
	const cfHDrop = 15
	drop, _, _ := user.NewProc("GetClipboardData").Call(cfHDrop)
	if drop == 0 {
		return []string{}, nil
	}
	// 索引为 UINT_MAX 时返回文件数，其他索引先查询不含终止符的路径长度。
	count, _, _ := query.Call(drop, 0xffffffff, 0, 0)
	files := make([]string, 0, count)
	for i := uintptr(0); i < count; i++ {
		size, _, err := query.Call(drop, i, 0, 0)
		if size == 0 {
			return nil, err
		}
		buf := make([]uint16, size+1)
		if n, _, err := query.Call(drop, i, uintptr(unsafe.Pointer(&buf[0])), size+1); n == 0 {
			return nil, err
		}
		files = append(files, windows.UTF16ToString(buf))
	}
	return files, nil
}
