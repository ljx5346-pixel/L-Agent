// Package paths 解析数据根目录及其下各路径，并生成与数据根目录绑定的管道名与互斥量名。
package paths

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// EnvHome 是覆盖数据根目录的环境变量。
const EnvHome = "MYAGENT_HOME"

// subDirs 是服务启动时必须存在的数据子目录。
var subDirs = []string{"credentials", "sessions", "spill", "logs", "bin"}

// Home 返回数据根目录：MYAGENT_HOME 优先，缺省为 %USERPROFILE%\.myagent。
func Home() string {
	if h := os.Getenv(EnvHome); h != "" {
		return h
	}
	if u, err := os.UserHomeDir(); err == nil {
		return filepath.Join(u, ".myagent")
	}
	return filepath.Join(os.Getenv("USERPROFILE"), ".myagent")
}

// Ensure 创建数据根目录及全部子目录。
func Ensure() error {
	home := Home()
	if err := os.MkdirAll(home, 0o700); err != nil {
		return err
	}
	for _, d := range subDirs {
		if err := os.MkdirAll(filepath.Join(home, d), 0o700); err != nil {
			return err
		}
	}
	return nil
}

func ConfigFile() string { return filepath.Join(Home(), "config.yaml") }

func StateDB() string { return filepath.Join(Home(), "state.db") }

func LogsDir() string { return filepath.Join(Home(), "logs") }

func BinDir() string { return filepath.Join(Home(), "bin") }

// PipeName 返回服务进程的命名管道全名。
func PipeName() string { return `\\.\pipe\myagent` + suffix() }

// MutexName 返回服务进程单实例互斥量名。
func MutexName() string { return `Local\myagent-daemon` + suffix() }

// suffix 仅在设置了 MYAGENT_HOME 时非空，使不同数据根目录的服务互不冲突。
// 哈希输入为小写的绝对路径，同一目录的不同大小写写法得到相同后缀。
func suffix() string {
	if os.Getenv(EnvHome) == "" {
		return ""
	}
	p := Home()
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	sum := sha256.Sum256([]byte(strings.ToLower(filepath.Clean(p))))
	return fmt.Sprintf("-%s", hex.EncodeToString(sum[:])[:8])
}
