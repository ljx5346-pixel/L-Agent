param(
    [ValidateSet('build', 'install')]
    [string]$Action = 'build',
    [switch]$NoRestart,
    [switch]$KillDesktop = $true
)

$ErrorActionPreference = 'Stop'
Set-Location $PSScriptRoot

function Invoke-WebBuild {
    Write-Host '[1/4] 构建前端并同步内嵌产物...' -ForegroundColor Cyan
    # 依赖缺失时先安装（web/node_modules 由 pnpm 生成）
    if (-not (Test-Path 'web/node_modules')) {
        pnpm --dir web install
        if ($LASTEXITCODE -ne 0) { throw 'pnpm install 失败' }
    }

    pnpm --dir web exec vite build
    if ($LASTEXITCODE -ne 0) { throw 'vite build 失败' }

    # 同步构建产物到桌面宿主内嵌目录，保留 .gitkeep 占位
    $dist = 'internal/desktop/dist'
    New-Item -ItemType Directory -Force $dist | Out-Null
    Get-ChildItem -Path $dist -Exclude '.gitkeep' -Force | Remove-Item -Recurse -Force
    Copy-Item -Path 'web/dist/*' -Destination $dist -Recurse -Force
}

function Stop-RunningMyAgent {
    param(
        [string]$Launcher,
        [string[]]$Targets
    )

    Write-Host '[3/4] 停止旧版后台服务并释放发布文件...' -ForegroundColor Cyan

    # 各安装路径共用命名管道，先请求服务退出并等待数据库落盘。没有运行中的服务时也可发布。
    & $Launcher daemon stop | Out-Host

    # 桌面和 MCP 共用 L.exe，断开管道后仍可能等待标准输入或托盘事件。
    $remaining = @(Get-Process -Name L -ErrorAction SilentlyContinue | Where-Object {
        $_.Path -and $Targets -contains $_.Path
    })

    foreach ($proc in $remaining) {
        if ($proc.HasExited) { continue }
        if (-not $KillDesktop) {
            throw "发布文件仍被占用：$($proc.Path)（PID $($proc.Id)）"
        }
        Write-Host "关闭旧进程 $($proc.Path)（PID $($proc.Id)）"
        try {
            Stop-Process -InputObject $proc -Force
        } catch {
            if (-not $proc.HasExited) { throw }
        }
        $proc.WaitForExit()
    }
}

function Invoke-GoBuild {
    param([string]$OutputExe)
    Write-Host '[2/4] 编译新版 L.exe...' -ForegroundColor Cyan

    $version = git describe --tags --always 2>$null
    if ($LASTEXITCODE -ne 0 -or -not $version) { $version = 'dev' }
    $commit = git rev-parse --short HEAD 2>$null
    if ($LASTEXITCODE -ne 0 -or -not $commit) { $commit = 'unknown' }
    $time = (Get-Date).ToUniversalTime().ToString('yyyy-MM-ddTHH:mm:ssZ')

    $pkg = 'github.com/ljx5346-pixel/L-Agent/internal/buildinfo'
    # -H=windowsgui：以 GUI 子系统链接，双击启动桌面端时系统不创建控制台窗口；
    # CLI 子命令由 cmd/myagent 的 attachParentConsole 按需接回调用方终端。
    $ldflags = "-H=windowsgui -X $pkg.Version=$version -X $pkg.Commit=$commit -X $pkg.BuildTime=$time"

    New-Item -ItemType Directory -Force dist | Out-Null
    go build -trimpath -ldflags $ldflags -o $OutputExe ./cmd/myagent
    if ($LASTEXITCODE -ne 0) { throw 'go build 失败' }
}

function Start-NewDaemon {
    param(
        [string]$ExePath
    )

    if ($NoRestart) {
        Write-Host '[4/4] 已跳过重启后台服务（-NoRestart）' -ForegroundColor Yellow
        return
    }

    Write-Host '[4/4] 启动新版后台服务...' -ForegroundColor Cyan
    # GUI 子系统程序接入管道，确保 PowerShell 等待启动命令结束再读取退出码。
    & $ExePath daemon start | Out-Host
    if ($LASTEXITCODE -ne 0) { throw "daemon start 失败: $ExePath" }

    $status = & $ExePath daemon status | Out-String
    if ($LASTEXITCODE -ne 0 -or $status -notmatch '(?m)^pid\D+(\d+)') {
        throw "无法确认新版后台服务状态：$status"
    }
    $service = Get-Process -Id ([int]$Matches[1])
    if ($service.Path -ine $ExePath) {
        throw "后台服务路径不匹配：$($service.Path)，预期 $ExePath"
    }
    Write-Host "完成！最新产物：$ExePath（daemon PID: $($service.Id)）" -ForegroundColor Green
}

$distExe = Join-Path $PSScriptRoot 'dist\L.exe'

$target = $distExe
if ($Action -eq 'install') {
    $binDir = Join-Path $env:USERPROFILE '.myagent\bin'
    $target = Join-Path $binDir 'L.exe'
    New-Item -ItemType Directory -Force $binDir | Out-Null
}

Invoke-WebBuild
# 编译失败时保留旧程序和运行中的服务。临时文件与目标同卷，便于原子替换。
$pendingExe = Join-Path $PSScriptRoot "dist\L.$PID.pending.exe"
try {
    Invoke-GoBuild -OutputExe $pendingExe
    Stop-RunningMyAgent -Launcher $pendingExe -Targets @($distExe, $target)
    if (Test-Path -LiteralPath $distExe) {
        [System.IO.File]::Replace($pendingExe, $distExe, [NullString]::Value)
    } else {
        [System.IO.File]::Move($pendingExe, $distExe)
    }
} finally {
    if (Test-Path -LiteralPath $pendingExe) {
        Remove-Item -LiteralPath $pendingExe -Force
    }
}
if ($Action -eq 'install') {
    Copy-Item -LiteralPath $distExe -Destination $target -Force
}
Start-NewDaemon -ExePath $target

if ($Action -eq 'install') {
    $userPath = [Environment]::GetEnvironmentVariable('Path', 'User')
    $entries = @($userPath -split ';' | Where-Object { $_ })
    if ($entries -notcontains $binDir) {
        [Environment]::SetEnvironmentVariable('Path', (($entries + $binDir) -join ';'), 'User')
        Write-Host "已将 $binDir 加入用户 PATH，新开终端后生效" -ForegroundColor Green
    }
}
