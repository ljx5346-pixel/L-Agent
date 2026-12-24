package runtime

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ljx5346-pixel/L-Agent/internal/design/catalog"
	"github.com/ljx5346-pixel/L-Agent/internal/design/engine"
)

const (
	artifactMetaFile = "artifact.json"
	distSubDirName   = "dist"
)

// artifactMetadata 记录最近一次成功构建产物的元信息，存放在用户数据目录（不污染稿件源码）。
type artifactMetadata struct {
	ArtifactGeneration int64    `json:"artifactGeneration"`
	SourceGeneration   int64    `json:"sourceGeneration"`
	SourceDigest       string   `json:"sourceDigest"`
	BuiltAt            int64    `json:"builtAt"`
	DurationMs         int64    `json:"durationMs"`
	Files              []string `json:"files,omitempty"`
}

// buildExecutionResult 是单次暂存目录构建的原始结果。
type buildExecutionResult struct {
	StageDir    string
	Success     bool
	DurationMs  int64
	Files       []string
	Diagnostics []Diagnostic
	Logs        []LogEntry
	Err         error
}

// draftRuntimeDataDir 返回该稿件在用户数据目录下的临时编译与运行状态目录。
func draftRuntimeDataDir(home, draftID string) string {
	return filepath.Join(home, "design", "runtime", draftID)
}

// inspectExistingArtifact 检查稿件目录中是否已有可用的最近一次成功构建产物。
func inspectExistingArtifact(home string, rec catalog.Record) (hasArtifact bool, distDir string, artGen int64, meta *artifactMetadata) {
	distDir = filepath.Join(rec.Dir, distSubDirName)
	indexPath := filepath.Join(distDir, "index.html")
	info, err := os.Stat(indexPath)
	if err != nil || info.IsDir() {
		return false, "", int64(rec.Manifest.ArtifactGeneration), nil
	}
	artGen = int64(rec.Manifest.ArtifactGeneration)
	metaPath := filepath.Join(draftRuntimeDataDir(home, rec.Manifest.ID), artifactMetaFile)
	if raw, readErr := os.ReadFile(metaPath); readErr == nil {
		var m artifactMetadata
		if json.Unmarshal(raw, &m) == nil {
			meta = &m
			if m.ArtifactGeneration > artGen {
				artGen = m.ArtifactGeneration
			}
		}
	}
	return true, distDir, artGen, meta
}

// runStagedBuild 在用户数据目录的独立暂存目录内运行 driver.mjs build，
// 避免开发服务器文件监视占用暂存目录句柄；失败时立即清理暂存目录，绝不触碰现有 dist。
func runStagedBuild(
	ctx context.Context,
	home string,
	rec catalog.Record,
	env preparedRuntime,
	gen int64,
	opts BuildOptions,
) buildExecutionResult {
	startedAt := time.Now()
	runtimeDir := draftRuntimeDataDir(home, rec.Manifest.ID)
	if err := os.MkdirAll(runtimeDir, 0o700); err != nil {
		diag := Diagnostic{
			Phase:      "build",
			Message:    fmt.Sprintf("创建构建暂存目录失败: %v", err),
			Generation: gen,
			Timestamp:  time.Now().UnixMilli(),
		}
		return buildExecutionResult{Diagnostics: []Diagnostic{diag}, Err: err}
	}
	stageDir := filepath.Join(runtimeDir, fmt.Sprintf("stage-%d-%s", gen, randomHex(4)))
	if err := os.MkdirAll(stageDir, 0o700); err != nil {
		diag := Diagnostic{
			Phase:      "build",
			Message:    fmt.Sprintf("初始化构建暂存目录失败: %v", err),
			Generation: gen,
			Timestamp:  time.Now().UnixMilli(),
		}
		return buildExecutionResult{Diagnostics: []Diagnostic{diag}, Err: err}
	}

	args := buildDriverArgs("build", rec, env, 0, stageDir, nil, opts.Sourcemap)
	spec := procSpec{
		Executable: env.NodeExecutable,
		Args:       args,
		WorkDir:    rec.Dir,
		Env:        env.envVars(),
	}

	var (
		diags       []Diagnostic
		logs        []LogEntry
		stderrLines []string
		files       []string
		durationMs  int64
		sawSuccess  bool
	)

	exitCode, runErr := runManagedCommand(ctx, spec,
		func(line string) {
			ev, parseErr := engine.ParseDriverEvent(line)
			if parseErr != nil {
				trimmed := strings.TrimSpace(line)
				if trimmed != "" {
					logs = append(logs, LogEntry{Level: "info", Message: trimmed, Timestamp: time.Now().UnixMilli()})
				}
				return
			}
			switch ev.Type {
			case "build_success":
				sawSuccess = true
				durationMs = ev.DurationMs
				files = append([]string(nil), ev.Files...)
			case "error":
				d := diagnosticFromEvent(ev, "build", gen)
				diags = mergeDiagnostic(diags, d)
			case "log":
				logs = append(logs, LogEntry{
					Level:     defaultString(ev.Level, "info"),
					Message:   ev.Message,
					Timestamp: time.Now().UnixMilli(),
				})
			}
		},
		func(line string) {
			trimmed := strings.TrimSpace(line)
			if trimmed != "" {
				stderrLines = append(stderrLines, trimmed)
			}
		},
	)

	if durationMs <= 0 {
		durationMs = time.Since(startedAt).Milliseconds()
	}

	if ctx.Err() != nil {
		_ = os.RemoveAll(stageDir)
		return buildExecutionResult{DurationMs: durationMs, Logs: logs, Err: ctx.Err()}
	}

	indexPath := filepath.Join(stageDir, "index.html")
	_, indexErr := os.Stat(indexPath)
	if runErr != nil || exitCode != 0 || !sawSuccess || indexErr != nil {
		_ = os.RemoveAll(stageDir)
		if len(diags) == 0 {
			msg := strings.Join(tailLines(stderrLines, 12), "\n")
			if msg == "" {
				if runErr != nil {
					msg = runErr.Error()
				} else if indexErr != nil {
					msg = "构建完成但未生成离线入口 index.html"
				} else {
					msg = fmt.Sprintf("静态构建失败（exit=%d）", exitCode)
				}
			}
			diags = append(diags, Diagnostic{
				Phase:      "build",
				Message:    msg,
				Generation: gen,
				Timestamp:  time.Now().UnixMilli(),
			})
		} else {
			sortDiagnosticsByRichness(diags)
		}
		errOut := runErr
		if errOut == nil {
			errOut = fmt.Errorf("%w: %s", ErrBuildFailed, diags[0].Message)
		} else {
			errOut = fmt.Errorf("%w: %v", ErrBuildFailed, errOut)
		}
		return buildExecutionResult{
			Success:     false,
			DurationMs:  durationMs,
			Diagnostics: diags,
			Logs:        logs,
			Err:         errOut,
		}
	}

	return buildExecutionResult{
		StageDir:   stageDir,
		Success:    true,
		DurationMs: durationMs,
		Files:      files,
		Logs:       logs,
	}
}

// publishArtifactAtomic 先在用户数据目录中原子发布不可变代次目录，再将产物原子切换至 <draftDir>/dist。
// 优先执行目录级原子改名（失败时立即回滚旧 dist）；若 Windows 下因开发服务器目录监视句柄
// 阻止改名 dist 目录，则降级为先落齐全部新资源文件、最后原子替换 dist/index.html，再清理旧资产。
func publishArtifactAtomic(home string, rec catalog.Record, stageDir string, gen int64) (string, error) {
	runtimeDir := draftRuntimeDataDir(home, rec.Manifest.ID)
	artifactsDir := filepath.Join(runtimeDir, "artifacts")
	if err := os.MkdirAll(artifactsDir, 0o700); err != nil {
		return "", err
	}
	genDir := filepath.Join(artifactsDir, fmt.Sprintf("gen-%d-%s", gen, randomHex(3)))
	if err := renameDirWithRetry(stageDir, genDir); err != nil {
		return "", fmt.Errorf("封存代次构建产物失败: %w", err)
	}

	distDir := filepath.Join(rec.Dir, distSubDirName)
	if err := swapDistDir(genDir, distDir, runtimeDir, gen); err != nil {
		// 目录改名被跨卷或 Windows 目录句柄阻断时，执行资产先落盘 + index.html 最后原子替换。
		if syncErr := syncDistAtomic(genDir, distDir); syncErr != nil {
			_ = os.RemoveAll(genDir)
			return "", fmt.Errorf("发布新 dist 失败: %w（目录切换原因: %v）", syncErr, err)
		}
	}

	pruneOldArtifactGens(artifactsDir, filepath.Base(genDir))
	return distDir, nil
}

// swapDistDir 尝试同卷目录级原子替换；先移出旧 dist 再移入新目录，第二步失败立即回滚。
func swapDistDir(genDir, distDir, runtimeDir string, gen int64) error {
	// 仅在 genDir 与 distDir 同卷时尝试目录直接改名，跨卷直接交由上层原子同步。
	if !sameVolume(genDir, distDir) {
		return errors.New("跨卷目录不支持直接改名")
	}
	// 复制一份供 dist 接管，保留 genDir 作为用户数据目录下的本代次校验副本。
	stageCopy := filepath.Join(runtimeDir, fmt.Sprintf("swap-%d-%s", gen, randomHex(4)))
	if err := copyDirTree(genDir, stageCopy); err != nil {
		_ = os.RemoveAll(stageCopy)
		return err
	}

	var backupDir string
	if _, statErr := os.Lstat(distDir); statErr == nil {
		backupDir = filepath.Join(runtimeDir, fmt.Sprintf("backup-%d-%s", gen, randomHex(4)))
		if err := renameDirWithRetry(distDir, backupDir); err != nil {
			_ = os.RemoveAll(stageCopy)
			return err
		}
	} else if !errors.Is(statErr, os.ErrNotExist) {
		_ = os.RemoveAll(stageCopy)
		return statErr
	}

	if err := renameDirWithRetry(stageCopy, distDir); err != nil {
		if backupDir != "" {
			_ = renameDirWithRetry(backupDir, distDir)
		}
		_ = os.RemoveAll(stageCopy)
		return err
	}

	if backupDir != "" {
		_ = os.RemoveAll(backupDir)
	}
	return nil
}

// syncDistAtomic 在目录改名被占用或跨卷时以原子入口切换方式更新 dist：
// 1. 先原子写入除 index.html 外的全部资源文件（Vite 资产带内容哈希，不干扰旧入口）；
// 2. 最后原子替换 dist/index.html 使新代次生效；
// 3. 清理不再属于新代次的陈旧资产文件。
func syncDistAtomic(srcDir, distDir string) error {
	if err := os.MkdirAll(distDir, 0o700); err != nil {
		return err
	}
	expected := make(map[string]struct{})
	var indexSrc string

	err := filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if path == srcDir {
			return nil
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		slashRel := filepath.ToSlash(rel)
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(distDir, rel), 0o700)
		}
		expected[slashRel] = struct{}{}
		if strings.EqualFold(slashRel, "index.html") {
			indexSrc = path
			return nil
		}
		return copyFileAtomic(path, filepath.Join(distDir, rel))
	})
	if err != nil {
		return err
	}
	if indexSrc == "" {
		return errors.New("构建产物缺少 index.html")
	}
	if err := copyFileAtomic(indexSrc, filepath.Join(distDir, "index.html")); err != nil {
		return err
	}

	// 清理 dist 内已失效的旧资产文件（不删除 dist 目录本身）。
	var staleFiles []string
	var dirs []string
	_ = filepath.WalkDir(distDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil || path == distDir {
			return nil
		}
		rel, err := filepath.Rel(distDir, path)
		if err != nil {
			return nil
		}
		if entry.IsDir() {
			dirs = append(dirs, path)
			return nil
		}
		if _, ok := expected[filepath.ToSlash(rel)]; !ok {
			staleFiles = append(staleFiles, path)
		}
		return nil
	})
	for _, f := range staleFiles {
		_ = os.Remove(f)
	}
	for i := len(dirs) - 1; i >= 0; i-- {
		_ = os.Remove(dirs[i])
	}
	return nil
}

func copyDirTree(srcDir, dstDir string) error {
	return filepath.WalkDir(srcDir, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcDir, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstDir, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o700)
		}
		return copyFileDirect(path, target)
	})
}

func copyFileDirect(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func copyFileAtomic(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	tmp, err := os.CreateTemp(filepath.Dir(dst), filepath.Base(dst)+".*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, dst); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

func sameVolume(a, b string) bool {
	va := strings.ToUpper(filepath.VolumeName(a))
	vb := strings.ToUpper(filepath.VolumeName(b))
	return va == vb
}

func pruneOldArtifactGens(artifactsDir, keepName string) {
	entries, err := os.ReadDir(artifactsDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if entry.Name() == keepName {
			continue
		}
		_ = os.RemoveAll(filepath.Join(artifactsDir, entry.Name()))
	}
}

// renameDirWithRetry 在 Windows 短暂文件句柄占用时短暂重试目录改名。
func renameDirWithRetry(src, dst string) error {
	var lastErr error
	for attempt := range 4 {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		time.Sleep(time.Duration(attempt+1) * 25 * time.Millisecond)
	}
	return lastErr
}

// persistArtifactGeneration 仅原子更新 design.json 中的 artifactGeneration 与用户数据目录中的 artifact.json，
// 不修改 Revision 与 UpdatedAt，避免干扰 S06 快照的乐观修订校验。
func persistArtifactGeneration(home string, rec catalog.Record, meta artifactMetadata) error {
	runtimeDir := draftRuntimeDataDir(home, rec.Manifest.ID)
	if err := os.MkdirAll(runtimeDir, 0o700); err == nil {
		if rawMeta, err := json.MarshalIndent(meta, "", "  "); err == nil {
			_ = writeFileAtomicSimple(filepath.Join(runtimeDir, artifactMetaFile), append(rawMeta, '\n'))
		}
	}

	manifestPath := rec.ManifestPath
	if manifestPath == "" {
		manifestPath = filepath.Join(rec.Dir, catalog.ManifestFileName)
	}
	info, err := os.Lstat(manifestPath)
	if err != nil {
		return err
	}
	if info.Mode()&os.ModeSymlink != 0 || info.IsDir() {
		return catalog.ErrUnsafePath
	}
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		return err
	}
	var m catalog.Manifest
	if err := json.Unmarshal(raw, &m); err != nil {
		return err
	}
	if int64(m.ArtifactGeneration) >= meta.ArtifactGeneration {
		return nil
	}
	m.ArtifactGeneration = int(meta.ArtifactGeneration)
	updated, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	updated = append(updated, '\n')
	// 使用 design.json.*.tmp 命名，与 catalog 及 history/files.go 的过滤规则保持一致。
	tmp, err := os.CreateTemp(filepath.Dir(manifestPath), "design.json.*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(updated); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, manifestPath); err != nil {
		_ = os.Remove(tmpName)
		return err
	}
	return nil
}

// cleanStaleRuntimeDirs 清理上次异常中断残留的暂存与备份目录。
func cleanStaleRuntimeDirs(home, draftID string) {
	runtimeDir := draftRuntimeDataDir(home, draftID)
	entries, err := os.ReadDir(runtimeDir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, "stage-") || strings.HasPrefix(name, "backup-") || strings.HasPrefix(name, "swap-") {
			_ = os.RemoveAll(filepath.Join(runtimeDir, name))
		}
	}
}

func buildDriverArgs(
	mode string,
	rec catalog.Record,
	env preparedRuntime,
	port int,
	outDir string,
	allowedOrigins []string,
	sourcemap bool,
) []string {
	fw := strings.ToLower(strings.TrimSpace(rec.Manifest.Framework))
	if fw == "" {
		fw = "auto"
	}
	args := []string{
		env.DriverScript,
		mode,
		"--root", rec.Dir,
		"--env", env.EnvRoot,
		"--framework", fw,
	}
	if mode == "dev" {
		args = append(args,
			"--host", "127.0.0.1",
			"--port", fmt.Sprintf("%d", port),
			"--watch-stdin",
		)
	} else {
		args = append(args,
			"--out", outDir,
			"--base", "./",
			"--offline",
		)
		// 生产构建默认关闭 sourcemap，仅在显式请求时开启。
		if sourcemap {
			args = append(args, "--sourcemap")
		}
	}
	if env.AdaptPlanPath != "" {
		args = append(args, "--adapt", env.AdaptPlanPath)
	}
	for _, dir := range env.AllowDirs {
		if strings.TrimSpace(dir) != "" {
			args = append(args, "--allow", dir)
		}
	}
	for _, origin := range allowedOrigins {
		if strings.TrimSpace(origin) != "" {
			args = append(args, "--allowed-origin", origin)
		}
	}
	return args
}

func diagnosticFromEvent(ev engine.DriverEvent, defaultPhase string, gen int64) Diagnostic {
	phase := strings.TrimSpace(ev.Phase)
	if phase == "" || (defaultPhase == "build" && (phase == "startup" || phase == "runtime")) {
		phase = defaultPhase
	}
	return Diagnostic{
		Phase:      phase,
		Code:       strings.TrimSpace(ev.Code),
		Message:    strings.TrimSpace(ev.Message),
		File:       strings.TrimSpace(ev.File),
		Line:       ev.Line,
		Column:     ev.Column,
		Frame:      ev.Frame,
		Generation: gen,
		Timestamp:  time.Now().UnixMilli(),
	}
}

// mergeDiagnostic 合并同代次重复错误，优先保留带文件路径、行号或代码片段的详细诊断。
func mergeDiagnostic(list []Diagnostic, next Diagnostic) []Diagnostic {
	if next.Message == "" {
		return list
	}
	for i := range list {
		cur := list[i]
		same := cur.Message == next.Message ||
			(cur.File != "" && cur.File == next.File && cur.Line == next.Line && cur.Column == next.Column)
		if !same {
			continue
		}
		if diagnosticRichness(next) > diagnosticRichness(cur) {
			list[i] = next
		}
		return list
	}
	return append(list, next)
}

func sortDiagnosticsByRichness(list []Diagnostic) {
	for i := 1; i < len(list); i++ {
		cur := list[i]
		curScore := diagnosticRichness(cur)
		j := i - 1
		for j >= 0 && diagnosticRichness(list[j]) < curScore {
			list[j+1] = list[j]
			j--
		}
		list[j+1] = cur
	}
}

func diagnosticRichness(d Diagnostic) int {
	score := 0
	if d.File != "" {
		score += 4
	}
	if d.Line > 0 {
		score += 2
	}
	if d.Column > 0 {
		score++
	}
	if d.Frame != "" {
		score += 3
	}
	if d.Code != "" {
		score++
	}
	return score
}

func tailLines(lines []string, max int) []string {
	if len(lines) <= max {
		return lines
	}
	return lines[len(lines)-max:]
}

func randomHex(n int) string {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(b)
}

func defaultString(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}
