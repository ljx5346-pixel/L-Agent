# T015/S08 聚合 RPC 契约与存储清洗

## 目标

补齐聚合的 RPC 契约与存储层写入校验。当前契约缺 `force`（刷新按钮仍读 60 秒缓存）、缺候选的 `via`/`viaPatch`/`fallback`（补丁角标无法渲染）、缺一键拒绝非临期与归属迁移等端点；存储层 `SaveAggregate` 只校验 JSON 合法性、不校验对象形态，migrate 与 backup 路径绕过清洗可直接落脏数据。

## 上下文与边界

- **文件范围**：改：`internal/api/api.go`、`internal/store/provider.go`、`internal/daemon/providers.go`；读：`internal/providers/aggregate/engine.go`
- **参考锚点**：`<REF_REPOS>\JetHub\src\jet-hub-rpc.ts`（`aggregate.catalog` 10640、`setRejected` 10649-10699、`clearRejected` 10706-10731、`setAllowed` 10743-10767、`setMerge` 含 `fromCanonicalId` 10776-10817、`clearMerges` 10820-10840、`setOrder` 10850-10868、`setOrderMode` 10876-10894、`rejectNonExpiring` 10909-10921、`activeProvider` 10942-10948、`expiryOrder` 10967-10975）；`types.ts`（候选与模型契约 1430-1468）；`jet-hub-store.ts`（四张表清洗 723-829）；`account-pool.ts`（各 `setAggregate*` 写入与 D4 渠道级拒绝降级 853-906、归属迁移 1008-1058）
- **参照样例**：后台服务装配与RPC处理函数注册，首例见 T001/S04@M0工程骨架与TUI外壳（commit T001/S04），对齐实现风格与结构
- **上游依赖**：S01 已定下键格式（NUL 分隔）与清洗口径；S07 已提供目录失效入口（`force` 刷新要走它）
- **下游交付**：补齐后的 RPC 契约与存储校验，供 S09 前端对齐使用

## 实现要点

1. **目录读支持 force**（对照 `jet-hub-rpc.ts:10640`、`aggregate-adapter.ts:976-983`）
   - `providers.aggregate.get` 从 `Empty` 参数改为带可选 `force` 的参数结构；`force: true` 时绕过 60 秒目录 TTL 重新读取。
   - JetHub 注释记录过「刷新按钮读缓存」这个缺陷并专门修掉，理由要落到注释里。
   - 走 S07 提供的失效入口，不自己另建一套。

2. **候选契约补字段**（对照 `types.ts:1430-1454`）
   - `AggregateCandidateSummary` 补 `via`、`viaPatch`、`fallback` 三个字段（`rejected` 由现有 `state` 三态覆盖，不必重复加）。
   - `via` 取值与 `canonical.go` 的归属来源一致（id / name / patch / user）；`viaPatch` 供前端渲染补丁角标——JetHub 规格要求补丁条目必须人工核查，角标是那个提醒。
   - `fallback` 来自 S01 补的 `isFallbackProvider`。
   - 模型的 `order`（每模型手工顺序数组）当前放在顶层 `order` 表里，语义等价，不必改成 JetHub 的模型内嵌形态。

3. **补端点**（对照 `jet-hub-rpc.ts` 各方法）
   - `aggregate.rejectNonExpiring`（10909-10921）：一键清掉「非临期」的白名单条目，回 `{cleared, allowed}`。JetHub 面板有对应按钮。
   - `aggregate.clearRejected`（10706-10731）：按模型或按渠道清拒绝表。
   - `aggregate.activeProvider`（10942-10948）：回当前活跃渠道。
   - `aggregate.setMerge`（10776-10817）：**必须带 `fromCanonicalId` 归属迁移**——把旧虚拟模型 key 下的拒绝/白名单/顺序条目随候选迁到新 key。整表覆盖做不到这件事，用户合并模型后会丢失该模型下所有门控设置。
   - `aggregate.clearMerges`（10820-10840）：支持按渠道清空，不必整表置空。
   - 各端点的返回值照 JetHub：回受影响的那几张表而非整份配置，让前端精确校正。

4. **写入形态校验**（对照 `jet-hub-store.ts:723-829`）
   - `store.SaveAggregate` 当前只做 `json.Valid`，不校验是 JSON 对象。字符串或数组能落库，下次 `parseSettings` 静默清空。
   - 改为按 JetHub `sanitize*` 口径在写入处校验：非对象退化 `{}`、逐级丢空层、只认显式 `true`。
   - `migrate` 与 `backup` 的直写路径必须同样过校验，不得绕过 `engine.UpdateSettings` 的清洗。

5. **顺序表键格式**（对照 `jet-hub-store.ts:789`、S01 的键格式决定）
   - S01 已把键统一为 NUL 分隔并让 `parseSettings` 丢弃不含 NUL 的旧键。存储层需要提供一次性迁移：把库里现存的斜杠旧键迁成 NUL 键，避免用户的手工顺序在升级后全部丢失。
   - 迁移必须在读路径上幂等，且不改变用户的排序意图。

6. **D4 渠道级拒绝降级的恢复路径**（对照 `account-pool.ts:853-906`）
   - 现有 `buildLogicalModels` 实现了「拒绝键全失配 ⇒ 该渠道全部候选按渠道拒绝」的降级读判据，与 JetHub 一致。
   - 补 `clearRejectionLayer` 对应的整层清除写路径（当前只能靠前端整表覆盖做，容易误删）。

## 约束与边界

- **不得丢失用户设置**：`setMerge` 的归属迁移与顺序表的键格式迁移是本片最容易造成数据丢失的两处，必须幂等且保守。
- 新增端点要与现有 `providers.aggregate.*` 命名与错误码约定一致（`rpc.InvalidParams` 等）。
- **不做事项**：不改 S01 的折算、排序与清洗判据本身；不改 S07 的缓存实现；不改前端（S09 消费本片契约）；不改死模型与失败分档（属 S03）。

## 验收标准

- `go build ./internal/...` 通过。
- 静态核对：
  - `aggregate.get` 支持 `force` 并绕过目录 TTL。
  - 候选契约含 `via`、`viaPatch`、`fallback`。
  - `rejectNonExpiring`、`clearRejected`、`activeProvider`、`setMerge`（带 `fromCanonicalId` 迁移）、`clearMerges`（支持按渠道）五个端点齐备。
  - `SaveAggregate` 校验 JSON 对象形态，migrate 与 backup 路径不再绕过校验。
  - 顺序表斜杠旧键有幂等迁移到 NUL 键的路径。
  - 有整层清除拒绝记录的写路径。
