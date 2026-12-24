# JetHub能力全量补齐 切片清单

**切片清单编号：** T009
**日期：** 2026-12-15

---

## 切片清单（流水）

| 编号 | 执行序 | 切片描述 | 目录/技术栈 | 文件范围 | Agent | 粒度 | 任务类别 | 模型 | 执行坐标 | 同类别参照 | 状态 | 备注 |
|------|-------|---------|-------------|---------|-------|------|---------|---------|-------|-----------|------|------|
| S01 | — | 核心缺陷修复、永久积分锁与账号调度维护<br/>修Buddy续期单位Bug与Trae/千问分档丢永久积分，补齐fail-closed永久锁、账号排序/429沉底/真测/重测重置/代理与新手任务RPC | `internal/providers/`、`internal/store/`、`internal/daemon/`、Go | 改：`internal/api/api.go`、`internal/store/migrations/0007_jethub_parity.sql`、`internal/store/provider.go`、`internal/providers/core/`、`internal/providers/buddy/`、`internal/providers/qwenwork/`、`internal/providers/trae/`、`internal/providers/codearts/`、`internal/providers/raccoon/`、`internal/daemon/providers.go`、`internal/daemon/provider_checkin.go`、`internal/daemon/provider_balances.go`、`internal/daemon/provider_maintenance.go` | general-purpose | 5 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash（high） | dsh --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | |
| S02 | — | 聚合引擎对齐、会话均衡与每日自动签到<br/>补齐实时临期探测RPC、倍率排序、三态门控、完整Failover/冷却、aggregate/auto、会话亲和均衡、每日自动签到与冷启动目录预热 | `internal/providers/`、`internal/daemon/`、Go | 改：`internal/api/api.go`、`internal/providers/aggregate/engine.go`、`internal/providers/aggregate/route.go`、`internal/providers/aggregate/auto.go`、`internal/providers/core/pool.go`、`internal/providers/core/auto_checkin.go`、`internal/providers/core/session_balance.go`、`internal/daemon/providers.go`、`internal/daemon/session.go` | general-purpose | 5 | 渠道账号池与调度引擎 | DeepSeek V4.1 Flash（high） | dsh --tier flash | 首例见 T005/S02@M3渠道中心与桌面界面升级 | ✅ | |
| S03 | — | 网关全能力与推理可靠性防护守卫<br/>补齐llm消息图片附件、300MiB请求上限、/v1/responses、/v1/reasoning-efforts、运行时启停与allow_lan及4个网关RPC，新增思考死循环与零输出守卫 | `internal/llm/`、`internal/providers/`、`internal/store/`、`internal/daemon/`、Go | 改：`internal/api/api.go`、`internal/llm/types.go`、`internal/llm/openai.go`、`internal/providers/core/provider.go`、`internal/providers/buddy/adapter.go`、`internal/store/config.go`、`internal/providers/gateway/protocol.go`、`internal/providers/gateway/handlers.go`、`internal/providers/gateway/efforts.go`、`internal/providers/gateway/responses.go`、`internal/providers/gateway/server.go`、`internal/providers/aggregate/guards.go`、`internal/providers/aggregate/engine.go`、`internal/providers/aggregate/route.go`、`internal/daemon/providers.go` | general-purpose | 4 | 后台服务装配与RPC处理函数注册 | DeepSeek V4.1 Flash 1214（high） | dsh --tier flash | 首例见 T001/S04@M0工程骨架与TUI外壳 | ✅ | 从原S03拆分（网关与守卫） |
| S04 | — | 前端契约补全、完整会话余量胶囊与模型分组恢复<br/>补全T009全部前端RPC类型，升级会话余量胶囊（60s轮询/浮层一键签到/自动签到开关）与模型列表分组/失效批量恢复 | `web/`、React + TypeScript | 改：`web/src/api/types.ts`、`web/src/api/parse.ts`、`web/src/api/client.ts`、`web/src/views/SessionView.tsx`、`web/src/views/SessionView.css`、`web/src/views/providers/ModelManagerModal.tsx`、`web/src/views/ProvidersView.tsx`、`web/src/views/ProvidersView.css`；读：`internal/api/api.go` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | MiniMax M4（high） | dsh --tier minimax | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S05 | — | 渠道账号管理对齐、三档资源包与加密备份界面<br/>供应商/账号拖拽排序、真测试/限流重测重置、永久锁、代理、新手领取、全局开关、三档余量分桶与资源包明细及加密备份弹窗 | `web/`、React + TypeScript | 改：`web/src/components/Icons.tsx`、`web/src/views/ProvidersView.tsx`、`web/src/views/ProvidersView.css`、`web/src/views/providers/BalanceOverviewTab.tsx`、`web/src/views/providers/BackupModal.tsx`、`web/src/views/providers/CreditBalanceChips.tsx`；读：`web/src/api/client.ts`、`web/src/api/types.ts` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | Gemini 4 Hydrogen（high） | agy-wsl --model gemini-4-hydrogen-high | 首例见 T003/S02@桌面端客户端重构 | ✅ | agy-wsl 在最终输出前触 15m 超时，全部 6 文件已落盘且 tsc/vite build 全绿 |
| S06 | — | 聚合面板、本地网关弹窗与90天热力图用量界面<br/>聚合按候选数降序/阻塞徽标/临期探测/三态/拖拽排序与移到确认、本地网关管理弹窗、90天热力图下钻删除与P50-P90展示 | `web/`、React + TypeScript | 改：`web/src/views/ProvidersView.tsx`、`web/src/views/ProvidersView.css`、`web/src/views/providers/AggregatePanel.tsx`、`web/src/views/providers/GatewayModal.tsx`、`web/src/views/providers/DailyHeatmapTab.tsx`、`web/src/views/providers/TaskCenterTab.tsx`、`web/src/views/providers/CommStreamTab.tsx`；读：`web/src/api/client.ts`、`web/src/api/types.ts` | react-developer（`~/agents/react-developer.md`） | 5 | Web桌面端基础架构与组件库 | DeepSeek V4.1 Flash（high） | dsh --tier flash | 首例见 T003/S02@桌面端客户端重构 | ✅ | |
| S07 | — | 真实逐包积分对账、90天P50-P90日账本与加密备份后端<br/>补齐逐包余额对账、UTC+8 90天日明细与P50/P90热力图/删除/导出RPC及PBKDF2+AES-GCM口令加密备份恢复RPC | `internal/providers/`、`internal/store/`、`internal/daemon/`、Go | 改：`internal/api/api.go`、`internal/store/ledger.go`、`internal/store/migrations/0008_ledger_p50_backup.sql`、`internal/providers/ledger/service.go`、`internal/providers/ledger/reconciler.go`、`internal/providers/backup/backup.go`、`internal/daemon/providers.go`、`internal/daemon/provider_checkin.go` | general-purpose | 4 | 配置文件与嵌入式库持久化层 | MiniMax M4（high） | dsh --tier minimax | 首例见 T001/S02@M0工程骨架与TUI外壳 | ✅ | 从原S03拆分（对账、账本与备份） |

---

## 委派详情索引

| 编号 | 详情文件 |
|------|---------|
| S01 | 切片清单-JetHub能力全量补齐-委派详情/S01-核心缺陷修复永久积分锁与账号调度维护.md |
| S02 | 切片清单-JetHub能力全量补齐-委派详情/S02-聚合引擎对齐会话均衡与每日自动签到.md |
| S03 | 切片清单-JetHub能力全量补齐-委派详情/S03-网关全能力防护守卫真实积分对账与备份后端.md |
| S07 | 切片清单-JetHub能力全量补齐-委派详情/S07-真实积分对账90天账本与加密备份后端.md |
| S04 | 切片清单-JetHub能力全量补齐-委派详情/S04-前端契约补全完整会话余量胶囊与模型分组恢复.md |
| S05 | 切片清单-JetHub能力全量补齐-委派详情/S05-渠道账号管理对齐三档资源包与加密备份界面.md |
| S06 | 切片清单-JetHub能力全量补齐-委派详情/S06-聚合面板本地网关弹窗与90天热力图用量界面.md |
