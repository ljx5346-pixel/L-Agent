// Package desktop 实现 MyAgent Windows Edge WebView2 原生桌面宿主与本地 HTTP/SSE 桥接服务。
package desktop

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedDist embed.FS

// distFS 返回内嵌前端静态资源根目录。
func distFS() (fs.FS, error) {
	return fs.Sub(embeddedDist, "dist")
}
