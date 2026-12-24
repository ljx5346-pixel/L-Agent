package desktop

import (
	_ "embed"
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/windows"
)

//go:embed app.ico
var appIconICO []byte

const (
	wmSetIcon = 0x0080
	iconSmall = 0
	iconBig   = 1
)

var (
	user32IconDLL             = windows.NewLazySystemDLL("user32.dll")
	procCreateIconFromResEx   = user32IconDLL.NewProc("CreateIconFromResourceEx")
	procSendMessageW          = user32IconDLL.NewProc("SendMessageW")
	procDestroyIcon           = user32IconDLL.NewProc("DestroyIcon")
)

type icoEntry struct {
	size int
	data []byte
}

func parseICOEntries(raw []byte) []icoEntry {
	if len(raw) < 6 {
		return nil
	}
	count := int(binary.LittleEndian.Uint16(raw[4:6]))
	if count <= 0 || len(raw) < 6+count*16 {
		return nil
	}
	entries := make([]icoEntry, 0, count)
	for i := 0; i < count; i++ {
		base := 6 + i*16
		w := int(raw[base])
		if w == 0 {
			w = 256
		}
		bytesInRes := int(binary.LittleEndian.Uint32(raw[base+8 : base+12]))
		offset := int(binary.LittleEndian.Uint32(raw[base+12 : base+16]))
		if offset < 0 || bytesInRes <= 0 || offset+bytesInRes > len(raw) {
			continue
		}
		entries = append(entries, icoEntry{
			size: w,
			data: raw[offset : offset+bytesInRes],
		})
	}
	return entries
}

func createHIconFromPNG(pngData []byte, desiredSize int) uintptr {
	if len(pngData) == 0 {
		return 0
	}
	hIcon, _, _ := procCreateIconFromResEx.Call(
		uintptr(unsafe.Pointer(&pngData[0])),
		uintptr(len(pngData)),
		1,          // fIcon = TRUE
		0x00030000, // dwVer
		uintptr(desiredSize),
		uintptr(desiredSize),
		0,
	)
	return hIcon
}

func pickICOData(entries []icoEntry, target int) []byte {
	var best []byte
	bestDiff := 1 << 30
	for _, e := range entries {
		diff := e.size - target
		if diff < 0 {
			diff = -diff
		}
		if diff < bestDiff {
			bestDiff = diff
			best = e.data
		}
	}
	return best
}

// applyWindowIcon 将内嵌的 L 应用图标设置到 Windows 桌面窗口的标题栏与任务栏，返回清理函数。
func applyWindowIcon(hwnd uintptr) func() {
	if hwnd == 0 {
		return func() {}
	}
	entries := parseICOEntries(appIconICO)
	if len(entries) == 0 {
		return func() {}
	}

	smallIcon := createHIconFromPNG(pickICOData(entries, 32), 32)
	bigIcon := createHIconFromPNG(pickICOData(entries, 256), 256)

	if smallIcon != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconSmall, smallIcon)
	}
	if bigIcon != 0 {
		procSendMessageW.Call(hwnd, wmSetIcon, iconBig, bigIcon)
	}

	return func() {
		if smallIcon != 0 {
			procDestroyIcon.Call(smallIcon)
		}
		if bigIcon != 0 {
			procDestroyIcon.Call(bigIcon)
		}
	}
}
