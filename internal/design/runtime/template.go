package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/engine"
)

// EnsureTemplate 在稿件目录尚未初始化入口模板时自动释放对应框架模板。
// 若稿件已存在 index.html（重开或已有源码），直接跳过，绝不覆盖或复活用户删除的源码文件。
func EnsureTemplate(rec catalog.Record) error {
	if strings.TrimSpace(rec.Dir) == "" {
		return fmt.Errorf("%w: 稿件目录为空", ErrInvalidParam)
	}
	indexHTML := filepath.Join(rec.Dir, "index.html")
	if info, err := os.Lstat(indexHTML); err == nil && !info.IsDir() {
		return nil
	}
	fw := engine.Framework(strings.ToLower(strings.TrimSpace(rec.Manifest.Framework)))
	if _, ok := engine.LookupFramework(fw); !ok {
		return fmt.Errorf("%w: 未注册的稿件框架 %q", ErrInvalidParam, rec.Manifest.Framework)
	}
	// Overwrite 为 false：即使 src/ 下已有部分手写源码，也只补齐缺失的模板文件，不覆盖已有源码。
	if err := engine.ExtractTemplate(fw, rec.Dir, engine.TemplateOptions{Overwrite: false}); err != nil {
		return fmt.Errorf("%w: 释放 %s 模板失败: %v", ErrStartFailed, fw, err)
	}
	return nil
}
