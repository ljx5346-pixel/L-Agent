// Package buddy 实现腾讯 CodeBuddy 系两个渠道（buddy 中国版 / workbuddy 国际版）的
// 登录续期、额度探测与流式对话适配器。
//
// 两个渠道共用同一套协议实现，只有产品配置（端点、platform、UA、产品码、内置模型目录）
// 不同；渠道之间互不引用，也不依赖 internal/core、internal/daemon 或 internal/desktop。
//
// 部分设计与实现翻译/借鉴自 JetHub（MIT License, Copyright (c) 2026 Jet）：
// src/buddy.ts、src/buddy-oauth.ts、src/buddy-auth.ts、src/buddy-balance-rank.ts、
// src/buddy-balance-selector.ts、src/buddy-adapter.ts、src/workbuddy-intl-activity.ts、
// src/product.ts。
//
// # 登录与续期协议要点
//
// 登录是**轮询式**（不是 OAuth 回调）：POST /v2/plugin/auth/state?platform=<platform>
// 取 state 与 authUrl → 打开系统浏览器 → 每秒轮询 GET /v2/plugin/auth/token?state=…
// （业务码 11217 = token 尚未就绪，继续轮询）→ 轮询 GET /v2/plugin/login/account?state=…
// （业务码 12151 = 账户信息尚未完成，继续轮询）。总超时 5 分钟，网络错误同样继续轮询而
// 不中断登录。续期走 POST /v2/plugin/auth/token/refresh，refresh_token 经 X-Refresh-Token
// 头提交。
//
// 三个必须记住的点：
//   - login/account 的 nickname **恒为空**，真正的昵称在 access_token 的 JWT 声明里
//     （nickname → preferred_username → name）。
//   - auth/token **只回相对秒数** expiresIn，绝对过期时刻须由 JWT 的 iat 换算，
//     否则凭据的 expires_at 永远是空串。
//   - access_token 有效期以**天**计（实测 60 / 30 / 28 天三批且在持续收缩），而续期调度
//     只在「距过期不足 1 小时」放行 ⇒ refresh_token 会闲置数十天被服务端作废
//     （实测 401 / code 12153）。故调度判据必须叠加「距上次签发满 7 天即续一次」。
//
// # 余额分档规则
//
// 账号余额按「积分何时作废」分档，用于选号排序与「锁定永久积分」保护：
//   - 判据是资源包的 **DeductionEndTime**（扣费截止），不是 CycleEndTime。
//     套餐包的计量周期是月度的（月底清零），但扣费截止在 8 年后，用 CycleEndTime 会把
//     每月刷新的套餐判成「马上作废」，锁定形同虚设。
//   - 距扣费截止不足 **15 天**的积分算临时（优先消耗），其余算永久。
//   - 到期时刻未知（缺失 / 0 / 非法）归入**永久桶**：宁可少用一个号，不可把长期积分
//     当快到期烧掉（不可逆损失）。
//   - 余额口径是 **CycleCapacityRemain**（本计费周期剩余，= IDE 顶部 Credits Balance），
//     不是终身口径 CapacityRemain（实测体验版终身剩 500 而本周期剩 0，那 500 扣不到）。
//   - 档位顺序：临时 > 永久 > 无可用；「锁定永久积分」时只剩永久积分的账号等同不可用。
//   - 分类是**时间的函数**，故只缓存余额原料，绝不缓存分类结果：一笔距到期 15.02 天的
//     积分会在几分钟内越线。
//
// # 换号与错误处置
//
// 上游的拒绝形态按处置分成四档，判据不可混用：
//   - 额度耗尽（业务码 14018，报文常包成 {"error":{"data":{"code":14018}}}）：换号，
//     冷却终点为服务端显式给出的时刻，没给则按 UTC+8 当日 24:00。
//   - 频率限流（HTTP 429 / 业务码 6004）：换号，冷却终点取报文里的「将在 … 重置」，
//     解析不出兜底 1 小时。
//   - 渠道校验（业务码 11128 且 msg 为 request illegal / conversation id missing）：
//     换号但**不写账号冷却**。该拒绝按账号生效，补齐三枚 X-Conversation-* 非空头即立刻可用，
//     写 30 分钟冷却会把一个健康账号凭空封掉。本实现三条出站路径都发三枚非空头。
//   - 内容级拦截（业务码 11140 / 安全审核措辞）：换号并写 30 分钟账号冷却。
//     ⚠️ 11128 **不得**整体并入本档：它至少四族子原因，只有「内容指纹」那一族换号有效。
//     内容指纹由 fingerprint.go 的窄改写链路处理（只改 system 与 assistant 正文）。
package buddy
