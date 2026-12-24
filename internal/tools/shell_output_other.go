//go:build !windows

package tools

func decodeShellOutput(data []byte) string { return string(data) }
