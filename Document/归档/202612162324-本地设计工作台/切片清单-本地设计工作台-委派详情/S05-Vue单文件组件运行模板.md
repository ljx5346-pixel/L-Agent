# S05 Vue单文件组件运行模板（委派）

- **参照样例**：Vue单文件组件编译适配，本片建立项目级首例，暂无历史提交。
- **任务边界**：见[主清单](../切片清单-本地设计工作台.md) S05 行及设计方案。前置 S03。只修改本行声明范围，不提交、不部署、不下发其他任务。

## 前置约束

- 宿主或网关响应统一注入 HTTP 安全响应头：`Strict-Transport-Security`、`Content-Security-Policy`、`X-Frame-Options`、`X-Content-Type-Options: nosniff`、`Referrer-Policy`、`Permissions-Policy`，并移除或改写 `Server` 版本头。
- 生产环境关闭 Swagger、OpenAPI、调试追踪及敏感管理端点（如 `hangfire`、`elmah`、`trace.axd`）。
- 前端构建产物严禁包含硬编码密钥、秘钥、Token 或内网 IP，生产构建默认关闭 sourcemap。

按实际涉及面执行。单机稿件沿用本机工作区授权，不引入租户系统。涉及预览时区分管理页与独立预览源，确保允许指定桌面来源嵌入。

## 差异点

- `internal/design/engine/vue/`：按 S03 的驱动入口注册 Vue 3 SFC 插件与 JS/TS 模板，支持组合式 API、scoped 样式和共享样式选项，锁定兼容编译器版本。
- `internal/design/engine/embed.go`：沿用 S03 的资源嵌入与错误格式，保证 Vue 独立解析，避免重复加载框架或把 Vue 装进 L 桌面工程。

## 验收标准

- 在独立模板目录使用对应 Vite 构建命令打包成功。（验证：编译）
- Vue 编译器与运行库锁匹配，桌面依赖无 Vue 改动。（验证：静态核对）
- 启动 Vue 模板，切换弹窗并修改子组件文案，DOM 随保存更新。离线产物可切换同一弹窗。（验证：实跑）
