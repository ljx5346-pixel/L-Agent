# S03 React与HTML运行模板（委派）

- **参照样例**：Vite多框架原型运行器，本片建立项目级首例，暂无历史提交。
- **任务边界**：见[主清单](../切片清单-本地设计工作台.md) S03 行及设计方案。无前置切片。只修改本行声明范围，不提交、不部署、不下发其他任务。

## 前置约束

- 宿主或网关响应统一注入 HTTP 安全响应头：`Strict-Transport-Security`、`Content-Security-Policy`、`X-Frame-Options`、`X-Content-Type-Options: nosniff`、`Referrer-Policy`、`Permissions-Policy`，并移除或改写 `Server` 版本头。
- 生产环境关闭 Swagger、OpenAPI、调试追踪及敏感管理端点（如 `hangfire`、`elmah`、`trace.axd`）。
- 前端构建产物严禁包含硬编码密钥、秘钥、Token 或内网 IP，生产构建默认关闭 sourcemap。

按实际涉及面执行。单机稿件沿用本机工作区授权，不引入租户系统。涉及预览时区分管理页与独立预览源，确保允许指定桌面来源嵌入。

## 差异点

- `internal/design/engine/`：参照 web/vite.config.ts，在独立资源包中提供锁定的 Vite 驱动、React 插件、HTML 入口、JS/TS 与可选 Tailwind、SCSS 配置，隔离 web 工程。驱动入口统一为 driver.mjs，依赖锁用 package-lock.json。
- `internal/design/engine/embed.go`：为 S05 留框架扩展入口。驱动接收稿根与环境路径，报告就绪地址、构建错误和退出，支持受限文件根、HMR、相对资源及离线导出，随 Go embed 分发模板与锁。嵌入入口固定为 embed.go。

## 验收标准

- 在独立模板目录使用对应 Vite 构建命令打包成功。（验证：编译）
- 模板锁与构建驱动独立于 web，HTML 和 TSX 均有入口。（验证：静态核对）
- 从模板启动 React，改可见标题后 DOM 更新。离线打开导出入口，交互可用且无远程资源请求。（验证：实跑）
