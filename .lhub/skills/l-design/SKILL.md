---
name: l-design
metadata:
  version: "1.1.0"
description: 本地设计工作台跨端协同技能：规范 Codex、Claude Code、AGY 与 L 内置会话接入 design_* MCP/内置工具、Windows/WSL 路径映射、项目栈复用、修改后观察自检、按轮快照及正式开发按需读取策略。
---

# 本地设计工作台使用指引（l-design）

## 1. 项目接入

L 内置会话直接使用原生 `design_*` 工具。外部客户端通过 L 的「项目初始化 → L MCP」接入，仅使用当前项目的配置。不要创建或更新用户级 MCP。请从项目根目录启动外部客户端，确保与 L 共享同一稿库。

## 2. Windows 与 WSL 路径映射

`myagent.exe` 运行在 Windows 宿主侧，工具返回的 `dir`、`sourceDir`、`entryPath`、`primaryFiles`、`artifactDir` 与 `artifactEntry` 均为 Windows 路径（如 `C:\Projects\MyProject\.lhub\designs\...`）。

- Windows 原生客户端直接使用工具返回的 Windows 路径读写文件。
- WSL 客户端用本地文件工具读写源码前，将 Windows 盘符路径 `X:\a\b` 或 `X:/a/b` 映射为 `/mnt/x/a/b`（盘符小写）；调用 `design_*` 工具的 `page` 等参数统一传正斜杠相对路径，不传跨系统绝对路径。
- 在 WSL 终端通过互操作启动 `L.exe mcp` 时，保持当前工作目录位于目标项目挂载路径 `/mnt/<drive>/...` 下，使 `L.exe` 取得一致的 Windows 工作区根并与 L 桌面端共享同一稿库。

## 3. 栈选择与项目复用

- 新建稿件前先检查目标页面所属前端包（多包仓库按目标包而非仓库根猜测）：核对锁文件、框架（`react`、`vue` 或 `html`）、样式方案（`tailwind`、`scss`、`css`）、UI 组件库与主题文件。
- 优先使用 `adaptMode: "project"`（多包仓库显式传 `targetPackage`）只读复用公共组件与主题样式；无现有工程、探索新方向或明确要求独立运行时使用 `adaptMode: "standalone"`。
- 原型源码与模拟数据只写在 `design_create` / `design_info` 返回的稿件目录内；禁止修改正式项目的 `package.json`、锁文件或业务入口，禁止让正式代码反向导入 `.lhub/designs/`。
- 绑定生产路由、鉴权或全局状态的正式组件先提取可展示边界或以模拟外观与模拟服务替代，不拉起真实写接口。
- 禁止直接修改 `.history/` 只读快照目录；直接用宿主 `read`、`edit`、`write`、`glob`、`grep` 按需读写目标文件，避免整页代码反复经过 MCP。

## 4. 修改后自检与视觉观察

| 能力 | 工具 | 用途 |
|---|---|---|
| 定位与建稿 | `design_list`、`design_create`、`design_info` | 查询稿件列表、创建模板稿、获取目录与历史版本索引 |
| 预览与构建 | `design_open`、`design_build`、`design_diagnostics` | 打开回环预览、离线静态构建、查询编译与运行诊断 |
| 观察与交互 | `design_inspect`、`design_interact`、`design_screenshot` | 获取 DOM/溢出/控制台摘要、复现交互、截取隔离页图像 |
| 版本与分叉 | `design_snapshot`、`design_restore`、`design_fork` | 封存快照、回退修订、分叉独立方案 |

- 新建稿件或开始改稿前先调用 `design_open` 打开绑定当前会话的桌面预览，让用户在首次修改时就能看到页面，不要等到轮末截图；改稿后通过 `design_diagnostics` 确认编译无误，需要离线产物时执行 `design_build`。
- `design_open` 的 `target` 显式传 `browser` 才唤起系统浏览器，传 `none` 只准备预览源不展示；外部客户端调用时保留明确传入的 `browser`、`none` 意图。
- 自检页面行为时先调用 `design_inspect` 获取 `observationId`、可见文本、`elements[].selector`、布局溢出 `overflow` 与 `console` 报错。
- 复用同一个 `observationId` 调用 `design_interact`（`action` 取 `click`、`input` 或 `scroll`）复现交互，随后携带同一 `observationId` 再次调用 `design_inspect` 或 `design_screenshot` 验证更新结果。
- 视觉模型可结合 `design_screenshot` 的图像内容与 `design_inspect` 结构化坐标共同核查；纯文本模型统一以 `design_inspect` 结构化摘要为准（`design_screenshot` 对纯文本模型仅返回观察摘要）。
- 每次观察核对返回中的 `revision` 与 `renderedGeneration` 是否对应当前修改；若因整页重载或版本切换导致会话失效，省略 `observationId` 重新定位。观察页与用户桌面/浏览器预览标签的弹窗、输入和滚动状态互不同步。

## 5. 按轮快照策略

- 外部 Agent 完成一轮有效修改并自检通过后，应在轮末调用 `design_snapshot`（传入 `id` 与当前看到的 `expectedRevision`）封存版本快照；源码内容未变时服务端幂等复用已有修订。
- L 内置会话在有效完成轮末由服务端按内容摘要自动封存快照，也可在关键节点显式调用 `design_snapshot`。
- 需要并行探索新思路时调用 `design_fork` 从指定修订分叉；需要回退时调用 `design_restore`（先封存在手改动再生成新修订）。

## 6. 正式开发阶段的按需读取策略

- 正式系统开发默认新开会话，禁止将设计阶段的旧讨论、试错过程、废弃方案或整棵原型源码树默认注入上下文。
- 仅读取用户已确认的定稿修订：按方案（稿件 `id`）调用 `design_info` 查看该方案的 `confirmed` 字段，再调用 `design.confirmed`（或 `design_info(id, revision)` 传入已确认的 `revision`）获取该版本的只读快照源码根 `sourceDir`、`entryPath`、`primaryFiles` 与 `artifactEntry`。
- 禁止开发会话读取当前稿或任何未确认变更；方案未确认、修订不存在或摘要校验失败时返回 `not found` / `conflict`，不得回退到最新稿。
- 仅按需读取选定版本快照中目标页面与相关组件源码（不要读取工作区在手稿中的未定稿改动），参考其视觉布局、样式与交互要点，按正式项目的组件体系、路由、表单校验、权限控制与真实数据服务实现。
