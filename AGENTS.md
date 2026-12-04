# AGENTS.md

本文件面向 AI 编程助手，用于说明 `new_checkin` 仓库的架构、约定、安全边界与开发注意事项。

## 项目概览

- **语言与运行时**：Go 1.25（单模块 `new_checkin`，所有业务代码位于根包 `package main`）。
- **前端资源**：服务端渲染 HTML 模板 + 原生 JS/CSS，通过 `//go:embed templates/*.html static/*` 编译进单一二进制。
- **数据存储**：纯 Go SQLite 驱动 `modernc.org/sqlite`（无需 CGO，可直接使用 `CGO_ENABLED=0` 交叉编译）。
- **浏览器自动化**：`github.com/chromedp/chromedp`，仅在需要无头浏览器登录/签到时调用系统 Chrome 或 Chromium。
- **公网认证**：`github.com/golang-jwt/jwt/v5`，用于校验 Cloudflare Access JWT。

## 目录与核心文件

| 路径 | 职责 |
| --- | --- |
| `main.go` | 入口、环境变量与密钥加载、HTTP Server 生命周期与优雅退出 |
| `web.go` | HTTP 路由、管理员登录/会话、账号表单校验（`readAccountForm`）与页面渲染 |
| `sites.go` | 站点配置 CRUD、内置预设站点、基础 URL 校验 |
| `checkin.go` | 签到主流程（`tokenCheckin`、`passwordCheckin`、`sessionCheckin`）、结果判定、定时调度器（`runScheduler`） |
| `browser.go` | `chromedp` 启动与环境隔离、表单提交、AnyRouter 浏览器内签到（`anyRouterBrowserCheckin`）、登录响应监听 |
| `batch.go` | 批量签到执行与结果汇总 |
| `store.go` | SQLite 打开、单连接限制、`PRAGMA user_version` 数据库迁移、账号与计划表读写 |
| `logs.go` | 签到日志记录、查询与按保留天数自动清理 |
| `secrets.go` | 账号凭据、代理与钉钉密钥的对称加密/解密与历史明文迁移 |
| `security.go` | 回环监听强制检查、公网 `Host`/`Origin` 防护、登录限速、站点与代理白名单 |
| `access.go` | Cloudflare Access JWKS 拉取与 JWT 校验 |
| `proxy.go` | 代理 URL 解析与 `http.Client` 构造 |
| `notify.go` | 钉钉机器人 Webhook 汇总通知与加签 |
| `templates/`、`static/` | 页面模板、表单联动逻辑（`forms.js`）、样式与主题切换 |
| `deploy/` | systemd unit、Nginx/Tunnel 示例、VPS 远程发布脚本 `release-vps.sh` |
| `.github/workflows/release.yml` | 推送 `vX.Y.Z` tag 时自动测试并构建 `.deb`（amd64/arm64）与 Windows `.exe` |

## 常用开发命令

```bash
# 运行全部单元测试（修改代码后必跑）
go test ./...

# 静态构建 Linux 二进制（与发布脚本一致）
CGO_ENABLED=0 go build -trimpath -o new_checkin .

# 本地运行（默认监听 127.0.0.1:8080，使用当前目录 checkin.sqlite3）
CHECKIN_ADMIN_PASSWORD='dev-password' go run .
```

- 不要提交本地生成文件（`.gitignore` 已忽略 `checkin.sqlite3*`、`new_checkin`、`deploy/service.env`、`deploy/release-vps.local.sh` 等）。
- 除非用户明确要求，不要擅自执行 `bash deploy/release-vps.sh` 向远端 VPS 发布，也不要推送 Git tag 触发 Release。

## 站点与签到逻辑约束

- **AnyRouter（`profile == "anyrouter"`）**：
  - 密码模式走 `anyRouterBrowserCheckin`（`browser.go`），在无头浏览器内完成 `/sign-in` 登录、查询签到状态、提交签到与刷新额度。
  - 虽然 `web.go` 与 `static/forms.js` 中仍兼容 `token` 选项，但 `https://anyrouter.top` 启用了边缘安全策略（ESA / Tengine，响应头 `X-Tengine-Error: denied...`），纯 HTTP `token` 请求会被拦截。修改相关逻辑或文档时需注意这一现状。
- **AgentRouter（`profile == "agentrouter"`）**：
  - 仅支持邮箱密码模式，通过 `browserLogin` 获取会话后请求 `/api/user/self` 确认签到。
- **普通 New API 站点（`profile == "token"`）**：
  - 通过 Go 直接发 HTTP 请求完成签到，不依赖浏览器。
- **人机验证与安全拦截**：
  - 检测到 `Cf-Mitigated: challenge`、Turnstile、二次验证或 `X-Tengine-Error: denied...` 时，应立即停止该次签到并提示用户前往站点网页处理。**禁止**编写绕过验证码或反爬挑战的代码。

## 修改代码时必须遵守的不变量

1. **安全边界不可弱化**：
   - `CHECKIN_ADDR` 必须保持仅允许回环 IP。
   - 公网模式下必须继续强制校验 `Host`、`Origin`/`Sec-Fetch-Site`、至少 16 字节管理员密码、`CHECKIN_DATA_KEY_FILE`、站点白名单（`CHECKIN_ALLOWED_SITE_URLS`）和代理白名单（`CHECKIN_PROXY_URL`）。
   - 启动 Chromium 时继续清除敏感环境变量（见 `openLoginBrowser`），并继续阻止登录 POST 重定向到非同源地址（见 `listenBrowserRequests`）。
2. **敏感信息保护**：
   - 账号密码、Cookie、令牌、代理地址、钉钉 Webhook/加签密钥写入数据库前须经 `a.secrets.seal(...)` 加密；日志和错误信息中不得输出明文凭据。
   - `checkin.sqlite3` 权限保持 `0600`，`db.SetMaxOpenConns(1)` 不要随意放开以免 SQLite 锁冲突。
3. **数据库迁移规范**：
   - 变更表结构时在 `store.go` 的 `initStore` 中按 `PRAGMA user_version` 递增版本（当前为 `9`），保持向前兼容，并在 `store_test.go` 中补充迁移测试。
4. **测试与文案**：
   - 涉及签到判定、浏览器逻辑、安全校验、代理、批量任务或数据库变更时，在对应的 `*_test.go` 中补充或更新单元测试，并确保 `go test ./...` 全部通过。
   - 面向用户的页面文案、错误提示及 `README.md` / `deploy/README.md` 统一使用简洁自然的简体中文。
