//go:build !windows

package main

// attachParentConsole 在非 Windows 平台无控制台可接，保留空实现以便入口代码跨平台编译。
func attachParentConsole() {}
