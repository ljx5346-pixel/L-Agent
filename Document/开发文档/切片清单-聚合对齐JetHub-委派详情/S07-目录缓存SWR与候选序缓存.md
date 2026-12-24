# T015/S07 目录缓存 SWR 与候选序缓存

## 目标

把渠道目录缓存改成 JetHub 的 stale-while-revalidate。当前实现 TTL 过期后在调用线程同步逐渠道打上游，而 `Stream` 每次请求都调 `ListModels`，于是每个 TTL 周期的首个请求要同步等全部渠道的目录读取之和——JetHub 专门为这个缺陷改过并记录了 7 秒 / 70 秒的真实报障。同时补上带 fingerprint 的候选序缓存。

## 上下文与边界

- **文件范围**：改：`internal/providers/aggregate/engine.go`；读：`internal/daemon/providers.go`
- **参考锚点**：`<REF_REPOS>\JetHub\src\aggregate-adapter.ts`（TTL 常量 116-152、`isCatalogFreshFor` 1198-1205、`catalogForListModels` 的 SWR 1788-1805、`startBackgroundCatalogRefresh` 单飞与放弃等待预算 1831-1860、`choiceCache` 与 `routingFingerprint` 1108-1138 与 2410-2416、空候选不缓存 2595-2597、目录落地清缓存 1283-1286）
- **参照样例**：渠道账号池与调度引擎，首例见 S01
- **上游依赖**：S01 已定下排序与折算口径（fingerprint 要覆盖 S01 改后的判据输入）
- **下游交付**：`providerCatalog` 的 SWR 行为、候选序缓存与失效入口，供 S08 的 `force` 刷新与 S10 的目录落地广播使用

## 实现要点

1. **stale-while-revalidate**（对照 `aggregate-adapter.ts:1788-1805`）
   - `providerCatalog` 命中新鲜缓存时同步返回；过期但有旧目录时**返回旧目录并起后台刷新，不 await**。
   - 只有完全没有旧目录（首次）才同步读取。
   - JetHub 注释记录的 7 秒 / 70 秒报障是本片的核心动机，理由要落到 Go 注释里。

2. **后台刷新单飞与放弃等待预算**（对照 `aggregate-adapter.ts:1831-1860`、`152`）
   - 后台刷新按渠道单飞：同一渠道同时只有一个刷新在跑。
   - 每次刷新带 ticket；等待方最多等 `AGGREGATE_BACKGROUND_REFRESH_TIMEOUT_MS`（60 秒）就放弃等待、继续用旧目录，不让刷新无限拖住请求。
   - 刷新失败不得把渠道冻结在不可用状态（现有「失败不缓存」的意图保留）。

3. **候选序缓存与 fingerprint**（对照 `aggregate-adapter.ts:1108-1138`、`2410-2416`、`2595-2597`）
   - 补候选序缓存，TTL 60 秒（`AGGREGATE_TTL_MS`）。
   - 缓存键含 `routingFingerprint`：拒绝表、白名单、顺序表、排序模式。JetHub 设 fingerprint 是为了兜「调用方忘记清缓存」，本片必须照做。
   - **空候选不缓存**：JetHub 明确如此，避免把一次瞬时的「全部不可用」固化 60 秒。

4. **目录失效入口**（对照 `aggregate-adapter.ts:1171-1205`、`1283-1286`）
   - 现有 `InvalidateCatalogs()` 清空全部渠道目录，在登录/启停/删除账号时调用——清得过宽但成本可控，保留。
   - 补目录落地时清候选序缓存与窗口/能力相关缓存（窗口缓存由 S02 建，落地清缓存的入口本片统一提供）。
   - 合并表变更要能经 fingerprint 体现，不需要额外失效调用。

5. **Snapshot 的重复计算**（对照 `internal/providers/aggregate/engine.go` 现状）
   - 当前 `Stream` 每次请求都走 `ListModels` → `Snapshot` → `ListAccounts` + 逐模型 `modelExpiry`，缓存读路径还每次调一遍 `pool.FilterModels`。
   - 候选序缓存要覆盖这条路径：命中缓存时不再重算整份目录推导。
   - 缓存命中路径上的 `FilterModels` 调用要保留（死模型与禁用模型过滤不能被缓存绕过），但可以并入缓存键的 fingerprint。

## 约束与边界

- **不能因为缓存引入错误路由**：候选序缓存的 fingerprint 必须覆盖全部影响选路结果的输入；漏一个就会让用户的开关「点了没反应」。
- 缓存是性能优化，不得改变任何选路语义。命中与未命中的选路结果必须逐字节一致。
- **不做事项**：不改 S01 的折算与排序判据本身；不改窗口口径（属 S02）；不改失败分档（属 S03）；不改追踪；不改 RPC 契约（S08 会给 `aggregate.get` 加 `force`）。

## 验收标准

- `go build ./internal/providers/aggregate/...` 通过。
- 静态核对：
  - `providerCatalog` 过期有旧目录时返回旧值并起后台刷新，不 await。
  - 后台刷新按渠道单飞，等待方有 60 秒放弃预算。
  - 候选序缓存存在，键含拒绝表/白名单/顺序表/排序模式，TTL 60 秒，空候选不入缓存。
  - 目录落地时清候选序缓存。
  - 缓存命中路径仍执行死模型/禁用模型过滤。
