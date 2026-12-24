// Package buildinfo 持有构建期注入的版本信息。
package buildinfo

// 三个变量由构建脚本通过 -ldflags "-X" 注入；未注入（如 go run）时保留缺省值。
var (
	Version   = "dev"
	Commit    = "unknown"
	BuildTime = "unknown"
)
