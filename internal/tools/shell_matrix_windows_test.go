package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestPowerShellMatrix(t *testing.T) {
	if os.Getenv("MYAGENT_SHELL_MATRIX") != "1" {
		t.Skip("设置 MYAGENT_SHELL_MATRIX=1 运行本机 PowerShell 对照实验")
	}
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	type probe struct {
		name, script string
		status       int
		out, stderr  string
	}
	checks := []probe{
		{"引导变量隔离", "if ($null -eq $source -and $null -eq $reader) { '独立' }", 0, "独立", ""},
		{"子进程存活检查", "python -c 'import os,time; print(os.getpid(),flush=True); time.sleep(15)'", -2, "", ""},
		{"命名块", "begin { '开始' } process { '中文' } end { '完成' }", 0, "完成", ""},
		{"命名块失败", "end { cmd /d /c exit 7 }", 1, "", ""},
		{"超时", "Start-Sleep 15", -2, "", ""},
		{"参数错误", "param($x)\nthrow '中文异常'", 1, "", "中文异常"},
		{"中文", "Write-Output '中文測試🚀'", 0, "中文測試🚀", ""},
		{"错误流", "[Console]::Error.WriteLine('中文错误')", 0, "", "中文错误"},
		{"无BOM", "Get-Content '中文 空格.txt'", 0, "中文", ""},
		{"有BOM", "Get-Content bom.txt", 0, "中文", ""},
		{"搜索", "(Select-String '中文 空格.txt' -Pattern '中文').Line", 0, "中文", ""},
		{"指定GBK", "if ($PSVersionTable.PSVersion.Major -eq 5) {Get-Content gb.txt -Encoding Default} else {Get-Content gb.txt -Encoding 936}", 0, "中文", ""},
		{"cmd", "cmd /d /c dir /b", 0, "中文 空格.txt", ""},
		{"ipconfig", "ipconfig | Out-Null; if ($LASTEXITCODE -eq 0) {'ok'}", 0, "ok", ""},
		{"git", "git -C '" + strings.ReplaceAll(root, "'", "''") + "' log -1 --format=验证%h", 0, "验证", ""},
		{"Python", "python -c 'print(chr(20013)+chr(25991)+chr(128640))'", 0, "中文🚀", ""},
		{"Python脚本", "python test.py", 0, "中文🚀", ""},
		{"Python错误流", "python test.py err", 0, "", "中文🚀"},
		{"原生GBK", "[Console]::OpenStandardOutput().Write([byte[]](214,208,206,196),0,4)", 0, "中文", ""},
		{"提前返回", "return '中文'", 0, "中文", ""},
		{"尾注释", "cmd /d /c exit 7 # 失败", 1, "", ""},
		{"找不到命令", "missing_command_myagent_matrix", 1, "", "*"},
		{"长错误流", "[Console]::Error.Write(('测'*30000))", 0, "", strings.Repeat("测", 21845)},
		{"密集引号", "$x='" + strings.Repeat("\"", 17000) + "'\n$x.Length", 0, "17000", ""},
		{"非BMP长文本", "$x='" + strings.Repeat("🚀", 17000) + "'\n$x.Length", 0, "34000", ""},
		{"子进程回收", "cmd /d /c ping -n 16 127.0.0.1 | Out-Null", -2, "", ""},
		{"Python管道", "'中文' | python -c 'import sys; print(sys.stdin.read().strip())'", 0, "中文", ""},
		{"Node", "node -p 'String.fromCodePoint(20013,25991)'", 0, "中文", ""},
		{"Go", "go version", 0, "go version", ""},
		{"写入回读", "Set-Content out.txt -Value '中文' -Encoding UTF8; Get-Content out.txt", 0, "中文", ""},
		{"重定向", "'中文' > out.txt; Get-Content out.txt", 0, "中文", ""},
		{"参数", "param($x='中文')\n$x", 0, "中文", ""},
		{"命名空间", "using namespace System.Text\n[Encoding]::UTF8.WebName", 0, "utf-8", ""},
		{"多行", "$x=@'\n中文 \"双引号\" '单引号'\n'@\n$x", 0, "中文 \"双引号\" '单引号'", ""},
		{"原生失败", "cmd /d /c exit 7", 1, "", ""},
		{"保留退出码", "cmd /d /c exit 7; exit $LASTEXITCODE", 7, "", ""},
		{"失败后成功", "cmd /d /c exit 7; '成功'", 0, "成功", ""},
		{"显式退出", "exit 9", 9, "", ""},
		{"异常", "throw '中文异常'", 1, "", "中文异常"},
		{"语法错误", "if (", 1, "", "*"},
		{"非终止错误", "Write-Error '中文错误'", 1, "", "中文错误"},
		{"错误后成功", "Write-Error '中文错误'; '成功'", 0, "成功", "中文错误"},
		{"标准输入", "[Console]::OpenStandardInput().ReadByte()", 0, "-1", ""},
		{"大量中文", "[Console]::Write(('中'*30000))", 0, strings.Repeat("中", 21845), ""},
		{"混合编码", "[Console]::WriteLine('中文'); [Console]::OpenStandardOutput().Write([byte[]](214,208,206,196),0,4)", 0, "中文\n中文", ""},
		{"取消", "Start-Sleep 15", -2, "", ""},
	}
	for _, n := range []int{29000, 30000, 32500, 50000, 100000} {
		checks = append(checks, probe{fmt.Sprint(n), "$x='" + strings.Repeat("中", n) + "'\nif ($x.Length -eq " + fmt.Sprint(n) + ") {'中文完整'}", 0, "中文完整", ""})
	}
	checks = append(checks, probe{"长脚本失败", "#" + strings.Repeat("中", 50000) + "\ncmd /d /c exit 7", 1, "", ""})
	for _, exe := range []string{"powershell", "pwsh"} {
		for _, c := range checks {
			t.Run(exe+"/"+c.name, func(t *testing.T) {
				t.Parallel()
				dir := t.TempDir()
				for name, v := range map[string]string{"中文 空格.txt": "中文", "bom.txt": "\ufeff中文", "gb.txt": "\xd6\xd0\xce\xc4", "test.py": "import sys\nprint('中文🚀',file=sys.stderr if len(sys.argv)>1 else sys.stdout)"} {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(v), 0600); err != nil {
						t.Fatal(err)
					}
				}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				timeout := 15
				if c.name == "超时" {
					timeout = 1
				} else if c.status == -2 {
					timer := time.AfterFunc(1200*time.Millisecond, cancel)
					defer timer.Stop()
				}
				raw, err := json.Marshal(map[string]any{"shell": exe, "command": c.script, "timeout_sec": timeout})
				if err != nil {
					t.Fatal(err)
				}
				start := time.Now()
				output, err := (&shellTool{ts: &toolset{cwd: dir}}).Execute(ctx, raw)
				if c.status == -2 {
					want := "取消"
					if c.name == "超时" {
						want = "超时"
					}
					if err == nil || !strings.Contains(err.Error(), want) || time.Since(start) > 4*time.Second {
						t.Fatalf("未能及时%s: %v", want, err)
					}
					if c.name == "子进程存活检查" {
						pid, parseErr := strconv.Atoi(strings.TrimSpace(output))
						if parseErr != nil {
							t.Fatal(parseErr)
						}
						h, openErr := windows.OpenProcess(windows.SYNCHRONIZE, false, uint32(pid))
						if openErr == nil {
							defer windows.CloseHandle(h)
							if s, waitErr := windows.WaitForSingleObject(h, 500); waitErr != nil || s != windows.WAIT_OBJECT_0 {
								t.Fatalf("进程仍存活 %d", pid)
							}
						} else if openErr != windows.ERROR_INVALID_PARAMETER {
							t.Fatal(openErr)
						}
					}
					return
				}
				if c.status == 0 && err != nil || c.status > 0 && (err == nil || !strings.HasSuffix(err.Error(), fmt.Sprintf("exit status %d", c.status))) {
					t.Fatalf("预期退出码 %d，实际 %v，输出 %.160q", c.status, err, output)
				}
				a, b, _ := strings.Cut(strings.ReplaceAll(output, "\r", ""), "[stderr]\n")
				if !strings.Contains(a, c.out) || (c.stderr == "" && b != "") || (c.stderr == "*" && b == "") || (c.stderr != "" && c.stderr != "*" && !strings.Contains(b, c.stderr)) {
					t.Fatalf("输出 %.100q 错误流 %.140q", a, b)
				}
				if (c.name == "大量中文" || c.name == "长错误流") && (!strings.Contains(output, "已截断") || strings.Contains(output, "�")) {
					t.Fatal("截断字符不完整")
				}
			})
		}
	}
}

func TestTextToolEncoding(t *testing.T) {
	ts := &toolset{cwd: t.TempDir()}
	for name, v := range map[string]string{"utf8": "中文", "bom": "\ufeff中文", "le": "\xff\xfe\x2d\x4e\x87\x65", "be": "\xfe\xff\x4e\x2d\x65\x87", "gbk": "\xd6\xd0\xce\xc4"} {
		if err := os.WriteFile(filepath.Join(ts.cwd, name), []byte(v), 0600); err != nil {
			t.Fatal(err)
		}
		for _, enc := range []string{"auto", map[string]string{"le": "utf-16le", "be": "utf-16be", "gbk": "gbk"}[name]} {
			raw, _ := json.Marshal(map[string]string{"path": name, "encoding": enc})
			got, err := (&readTool{ts: ts}).Execute(context.Background(), raw)
			if err != nil || got != "1\t中文\n" {
				t.Errorf("read %s %q %v", name, got, err)
			}
			raw, _ = json.Marshal(map[string]string{"path": name, "encoding": enc, "pattern": "^中文$"})
			got, err = (&grepTool{ts: ts}).Execute(context.Background(), raw)
			if err != nil || !strings.Contains(got, "1: 中文") {
				t.Errorf("grep %s %q %v", name, got, err)
			}
		}
	}
}

func TestShellSplitOutput(t *testing.T) {
	for _, sample := range []struct {
		input, want string
		limit       int
	}{{"中文", "中", 4}, {"\xd6\xd0\xce\xc4", "中", 3}, {"🚀", "", 2}} {
		out := &capWriter{limit: sample.limit}
		_, _ = out.Write([]byte(sample.input))
		if got := out.String(); !strings.HasPrefix(got, sample.want+"\n...") {
			t.Fatal(got)
		}
	}
	w := &capWriter{limit: 128}
	for _, b := range []byte("中文\n\xd6\xd0\xce\xc4\n🚀") {
		_, _ = w.Write([]byte{b})
	}
	if got := w.String(); got != "中文\n中文\n🚀" {
		t.Fatal(got)
	}
}

func TestShellEnvironment(t *testing.T) {
	t.Setenv("PYTHONIOENCODING", "gbk")
	t.Setenv("PYTHONUTF8", "0")
	cmd, err := shellCommand("", "echo 用户脚本")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(strings.Join(cmd.Args, " "), "用户脚本") {
		t.Fatal("正文进入命令行")
	}
	env := "\n" + strings.Join(cmd.Environ(), "\n") + "\n"
	for _, v := range []string{"PYTHONIOENCODING=gbk", "PYTHONUTF8=0"} {
		if !strings.Contains(env, "\n"+v+"\n") {
			t.Fatal(v)
		}
	}
}
