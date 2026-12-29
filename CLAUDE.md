## 项目简介

MyAgent 是用 Go 编写的个人专用 Agent 工具，单文件可执行程序，Windows 原生桌面客户端（Edge WebView2 内嵌 React 前端），在本机 Windows 上完全取代 DeepSeek Harness 桌面端。功能覆盖：Agent 执行器（承接 dev-pro 原本下发给 DSH 的切片）、dev-pro 全流程编排（主Agent 开工前由用户选择）、终端与执行器日志观测、渠道中心（JetHub 移植）、微信 IM（DSH-IM 微信渠道移植）、可配置的自动化任务。

- 参考源码（只读，不在其中修改或构建）：`<ref-repos>/DSH`（DSH 宿主，借鉴设计）、`<ref-repos>/JetHub`（渠道中心，按模块翻译）、`<ref-repos>/IM`（只翻译 `src/channels/weixin`）。三者均为 MIT 许可。
- 当前仓库已完成 M0/M1 服务端底座（`daemon`/`rpc`/`store`/`llm`/`session`/`core`/`approval`/`tools`/`skills`/`mcp`/`executor`），桌面端由原 TUI 切换为 WebView2 + React 桌面客户端。

## 代码结构与技术栈

| 目录 | 角色 | 技术栈 |
|---|---|---|
| `cmd/myagent/` | 子命令入口（daemon / desktop / dispatch / im send / migrate） | Go 1.27 |
| `internal/` | 服务端业务模块、WebView2 桌面宿主、渠道中心、微信、自动化 | Go 1.27；go-webview2（零 CGO）、modernc.org/sqlite、go-winio、chromedp、goja、MCP Go SDK |
| `web/` | 桌面客户端前端（构建产物经 `go:embed` 打入 `myagent.exe`） | Vite、React、TypeScript |

## 文档存放约定

| 用途 | 位置 | 生命周期 |
|---|---|---|
| 任务清单（dev-pro 唯一过程文档） | `Document/开发文档/任务清单-<范围>.md` | 单轮，dev-archive 归档 |
| 委派任务详情 | `Document/开发文档/任务清单-<范围>-委派详情/S{n}-<短标题>.md` | 单轮，dev-archive 归档 |
| 任务类别登记表 | `Document/开发文档/切片类别登记.md`（文件名历史沿用，不改名） | 项目级长期，禁止归档 |
| 问题清单 | `Document/开发文档/问题清单.md` | 项目级长期，归档时已完结条目移入 `Document/归档/问题清单/`（每 50 号一个文件）+ 留水位线 |
| 归档目录 | `Document/归档/YYYYMMDDHHMM-<范围>/` | 永久 |
| 问题清单归档 | `Document/归档/问题清单/问题清单-P{起}-P{止}.md` | 永久 |
| 技术文档（架构/方案/规范） | 按类型落 `Document/<类型>/`，见规范文档索引 | 随功能演进 |
| 数据备份快照 | `Document/数据备份/` | 不进版本库 |
| 项目专属技能与智能体 | `.lhub/skills/`、`.lhub/agents/`（各工具通过 Junction 软连） | 项目级长期 |

## 工作约束

**`CLAUDE.md` 是本项目面向所有 AI 开发工具的唯一说明文档。** 根目录下其它工具入口文件（`AGENTS.md` 等）只做转读，不得在其中重复或分叉写项目说明；项目约定发生变化时只改本文件。

**项目专属技能与智能体**：统一在项目根 `.lhub/` 下维护（`.lhub/skills/` 与 `.lhub/agents/`），通过 Junction 软连供全工具共享；严禁在各工具连接点内分叉维护。

**参考源码只读**：参考仓库下的 DSH、JetHub、IM 不修改、不提交、不在其中构建。翻译自这些项目的 Go 源文件在文件头保留原项目名称与版权声明。

**渠道移植前置阅读**：移植 JetHub 某个渠道前，先读 `<ref-repos>/JetHub/docs/agent-notes/` 下该渠道的 `providers-*.md` 与 `protocol-wire.md`。

**开发协议与服务端选型**：自 T018 起 dev-pro 调度协议切到服务端选型（`internal/daemon/selection.go`、`internal/selection/`）。主 Agent 可运行 `pick-model.py --plan` 批量选型，也可直接提交任务。规划和直接提交都优先使用用户指派 `userAssignment`（model、instruction），无需二次确认。主 Agent 可用 `agentAssignment`（model、reason）调整自动推荐，不覆盖用户指派。规划异常时沿用用户指令直接下发。反馈、档案和评分故障不阻断正常委派与回收，清单完成标记不作验收评价。跨项目时显式指定目标工作区（MCP 用 `workspacePath`，原生 dispatch 用 `project`，CLI 用 `--project`），规划、提交、等待与回收沿用同一目标，省略目标时 MCP 与原生工具默认使用当前工作区。下发提交任务事实 `facts` 与委派快照 `delegation` 并沿用计划，回收时按运行提交验收评价（`task.review.submit`），下一次下发即用最新有效样本。

- 清单文件名新旧并存：新协议用 `任务清单-<范围>.md` 与「**任务清单编号：**」，旧宿主、T018 及更早沿用 `切片清单-<范围>.md` 与「**切片清单编号：**」；两套表头与归档由 `internal/daemon/slices.go` 一并解析。历史清单与已归档清单不改名、不回写。
- 清单编号续接沿用 `Document/开发文档/切片清单编号.json`（文件名不改），新建清单前按 `dev-pro/reference/slice-list-format.md` 的水位线规则取最大值，新旧编号不并行发号。
- 项目级登记表文件名仍为 `Document/开发文档/切片类别登记.md`，只作类别命名与参照样例定位，不再影响选档。

## 规范文档索引

- 编码规范：暂缺（`Document/编码规范/` 已建目录、文档待补；按 Go 官方惯例与同模块现有写法执行）
- 架构设计：`Document/架构设计/MyAgent架构设计.md`（总体架构、模块划分、各子系统设计、技术选型、里程碑）、`Document/架构设计/桌面端技术方案.md`（WebView2 桌面宿主与 React 前端方案）
- 通信协议规范：暂缺（命名管道 JSON-RPC 方法定义随 M0 补入）
- 数据字典：暂缺（`Document/数据字典/` 已建目录、文档待补）
- 需求分析：暂缺（`Document/需求分析/` 已建目录、文档待补）
- 运维文档：暂缺（`Document/运维文档/` 已建目录、文档待补）
- 开发文档体系：`Document/开发文档/` 已建目录，过程文件按需生成
