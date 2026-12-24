# 聚合对齐 JetHub 切片清单

**切片清单编号：** T015
**日期：** 2026-12-23

---

## 范围与全局约束

- **渠道范围**：维持现有 6 家（workbuddy、buddy、qwenwork、trae、codearts、raccoon），**不新增渠道**。JetHub 的 20+ 家渠道实现一律不移植。
- **移植原则**：全部照 `<REF_REPOS>\JetHub\src\` 源码直译，不重新设计、不做取舍优化。JetHub 源码里用血泪审计换来的注释与判据必须一并落到 Go 注释里。
- **参考源码只读**：不得修改 JetHub 任何文件。翻译产出的 Go 文件头保留 JetHub 版权声明。
- **不做事项**：不新建测试工程、不写测试代码；不做部署；不扩渠道。

---

## 切片清单（流水）

S01 与 S06 无冲突，首批并行。S01 完成后 S02、S03、S07 可并行（改动文件互不重叠）。S03 完成后 S04、S05 可并行。S07 完成后 S08，S08 完成后 S09。S05 完成后 S10。

| 编号 | 执行序 | 切片描述 | 目录/技术栈 | 文件范围 | Agent | 粒度 | 任务类别 | 模型 | 执行坐标 | 同类别参照 | 状态 | 备注 |
|------|-------|---------|-------------|---------|-------|------|---------|---------|-------|-----------|------|------|
| S01 | — | 临期折算与候选排序对齐 JetHub 口径<br>按 JetHub `aggregate-core.ts` / `aggregate-expiry.ts` 改正未知当可用、按模型过滤限流账号、UNUSABLE 不参与排序三类偏差，并补兜底渠道与键格式统一 | `internal/providers/aggregate/`、Go | 改：`internal/providers/aggregate/engine.go`、`internal/providers/aggregate/canonical.go`、`internal/providers/aggregate/auto.go`；读：`internal/providers/core/provider.go`、`internal/providers/core/pool.go` | general-purpose | 8 | 渠道账号池与调度引擎 | Gemini 4 Neon（high） | agy --model gemini-4-neon-high | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S01.20261223.a1 runId=20261223-170328-c6ea167c |
| S02 | — | 上下文窗口取候选集最大值并补降级链<br>按 JetHub `contextWindowFor` 改正取首个候选的偏差，补 200k 兜底、131072 冷帧与退化 TTL | `internal/providers/aggregate/`、Go | 改：`internal/providers/aggregate/window.go`；读：`internal/providers/aggregate/engine.go`、`internal/daemon/session_window.go` | general-purpose | 6 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash 1214（high） | self --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S02.20261223.a1 runId=20261223-171310-5f52c600；与 S07 共改 engine.go，两片合并为一次提交 |
| S03 | — | 路由失败分档、死模型判据与零输出守卫对齐<br>按 JetHub `classifyFailure` / `dead-model-store.ts` / `zero-output-guard.ts` 补 code 维度分档、收紧死模型判据并加 TTL、修正零输出误分类 | `internal/providers/`、Go | 改：`internal/providers/aggregate/route.go`、`internal/providers/aggregate/guards.go`、`internal/providers/core/pool.go`；读：`internal/llm/types.go`、`internal/providers/core/provider.go` | general-purpose | 8 | 渠道账号池与调度引擎 | GPT-6.3 Astra high | codex -m gpt-6.3-astra -c model_reasoning_effort=high | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S03.20261223.a1 runId=20261223-171310-55e40afd |
| S04 | — | 任务租约补齐上报与释放语义<br>按 JetHub `aggregate-lease.ts` 补 reportLeaseAccount、releaseOtherProviders、releaseUnit、touch 与 failed/aborted 不计入占用 | `internal/providers/aggregate/`、`internal/daemon/`、Go | 改：`internal/providers/aggregate/lease.go`、`internal/daemon/session.go`；读：`internal/providers/aggregate/route.go` | general-purpose | 6 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash 1214（high） | self --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S04.20261223.a1 runId=20261223-173447-00bb323b |
| S05 | — | 路由追踪落盘、脱敏与事件粒度<br>按 JetHub `aggregate-trace.ts` 补落盘日志、2MB 滚动、redact 脱敏与九类事件，并接线 OnTrace | `internal/providers/aggregate/`、`internal/daemon/`、Go | 改：`internal/providers/aggregate/trace.go`（新建）、`internal/daemon/providers.go`；读：`internal/providers/aggregate/route.go`、`internal/paths/paths.go` | general-purpose | 6 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash 1214（high） | self --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S05.20261223.a1 runId=20261223-174110-a4c74c9b |
| S06 | — | 四家渠道补齐模型推理档位采集<br>按 JetHub 各渠道 adapter 的 declaredEfforts 口径补 trae、raccoon、codearts、qwenwork 的 ReasoningEfforts | `internal/providers/`、Go | 改：`internal/providers/trae/models.go`、`internal/providers/raccoon/models.go`、`internal/providers/raccoon/raccoon.go`、`internal/providers/codearts/models.go`、`internal/providers/qwenwork/models.go`；读：`internal/providers/core/provider.go` | general-purpose | 6 | 外部协议客户端封装 | Gemini Helium（high） | agy-wsl --model gemini-helium-high | 首例见 T014/S01@微信与定时任务 | ✅ | requestId=T015.S06.20261223.a1 runId=20261223-170328-92aa3096 |
| S07 | — | 目录缓存改 stale-while-revalidate 并补候选序缓存<br>按 JetHub `catalogForListModels` 补返回旧目录加后台单飞刷新、60s 放弃等待预算与带 fingerprint 的候选序缓存 | `internal/providers/aggregate/`、Go | 改：`internal/providers/aggregate/engine.go`；读：`internal/daemon/providers.go` | general-purpose | 7 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash 1214（high） | self --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S07.20261223.a1 runId=20261223-171310-b58ad267；与 S02 共改 engine.go，两片合并为一次提交 |
| S08 | — | 聚合 RPC 契约与存储清洗补齐<br>按 JetHub `jet-hub-rpc.ts` 补 force、via/viaPatch/fallback 字段、rejectNonExpiring、clearRejected、activeProvider、setMerge 归属迁移与写入形态校验 | `internal/api/`、`internal/store/`、`internal/daemon/`、Go | 改：`internal/api/api.go`、`internal/store/provider.go`、`internal/daemon/providers.go`；读：`internal/providers/aggregate/engine.go` | general-purpose | 7 | 后台服务装配与RPC处理函数注册 | DeepSeek V4.1 Flash 1214（high） | self --tier flash | 首例见 T001/S04@M0工程骨架与TUI外壳 | ✅ | requestId=T015.S08.20261223.a1 runId=20261223-175126-c739bdfc |
| S09 | — | 聚合面板前端交互对齐 JetHub<br>按 JetHub `aggregate-panel-logic.js` 修正门控写表红线、独立成新模型校验，补搜索、一键拒绝非临期、强制刷新、补丁角标并删上下箭头 | `web/src/views/`、React + TypeScript | 改：`web/src/views/providers/AggregatePanel.tsx`、`web/src/views/ProvidersView.tsx`；读：`web/src/api/types.ts`、`web/src/api/parse.ts` | react-developer（`~\.claude\agents\react-developer.md`） | 7 | 交互管理视图与数据接线 | Gemini Helium（high） | agy-wsl --model gemini-helium-high | 首例见 T014/S09@微信与定时任务 | ✅ | requestId=T015.S09.20261223.a1 runId=20261223-182414-c6d16a5a；执行器空闲超时被终止，改动已完整落盘，vite build 在 Windows 侧验证通过 |
| S10 | — | 推理档位展示名与目录落地广播<br>按 JetHub `AGGREGATE_EFFORT_LABELS` 补中文展示名，按 `onCatalogLanded` 补目录落地后广播 | `internal/providers/gateway/`、`internal/daemon/`、Go | 改：`internal/providers/gateway/efforts.go`、`internal/daemon/providers.go`；读：`internal/providers/aggregate/engine.go` | general-purpose | 4 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash 1214（high） | self --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | requestId=T015.S10.20261223.a1 runId=20261223-182414-2f42f0c9 |

---

## 委派详情索引

| 编号 | 详情文件 |
|------|---------|
| S01 | 切片清单-聚合对齐JetHub-委派详情/S01-临期折算与候选排序对齐.md |
| S02 | 切片清单-聚合对齐JetHub-委派详情/S02-上下文窗口与降级链.md |
| S03 | 切片清单-聚合对齐JetHub-委派详情/S03-失败分档死模型与零输出.md |
| S04 | 切片清单-聚合对齐JetHub-委派详情/S04-任务租约上报与释放.md |
| S05 | 切片清单-聚合对齐JetHub-委派详情/S05-路由追踪落盘与脱敏.md |
| S06 | 切片清单-聚合对齐JetHub-委派详情/S06-渠道推理档位采集.md |
| S07 | 切片清单-聚合对齐JetHub-委派详情/S07-目录缓存SWR与候选序缓存.md |
| S08 | 切片清单-聚合对齐JetHub-委派详情/S08-聚合RPC契约与存储清洗.md |
| S09 | 切片清单-聚合对齐JetHub-委派详情/S09-聚合面板前端对齐.md |
| S10 | 切片清单-聚合对齐JetHub-委派详情/S10-档位展示名与目录广播.md |
