# AnyRouter/AgentRouter 签到面板

Go + SQLite 单二进制 Web 签到面板，用于管理多站点账号、定时签到、额度查询与钉钉通知。

## 支持站点

| 站点 / 类型 | 账号凭据 |
| --- | --- |
| AnyRouter（最新版） | 仅支持用户名或邮箱 + 密码（需浏览器） |
| AgentRouter | 邮箱 + 密码（需浏览器） |
| New API（访问令牌） | 访问令牌；站点要求时勾选并填写 `New-Api-User` |

### AnyRouter 账号配置

`anyrouter.top` 自动签到只支持用站点用户名或邮箱加密码登录。请先在站点设置密码，再在面板选择「账号密码」并填写登录信息。面板中的访问令牌选项兼容其他 New API 站点。

AnyRouter 的边缘安全防护会拦截直接发出的 HTTP 令牌签到请求，已观察到 Tengine 响应头 `X-Tengine-Error: denied by http_custom`。边缘安全加速（ESA，Edge Security Acceleration）可在边缘节点使用 Web 应用防火墙（WAF，Web Application Firewall）和自定义防护规则过滤 HTTP 请求。[阿里云 ESA WAF 文档](https://www.alibabacloud.com/help/zh/edge-security-acceleration/esa/user-guide/waf-overview/)

设置密码：
![img.png](img.png)

登录用户名：
![img_1.png](img_1.png)

### AnyRouter 自动签到流程

1. 程序在运行面板的机器上启动无头 Chrome 或 Chromium，打开 AnyRouter 的 `/sign-in` 页面，填写账号和密码并提交网页登录表单。
2. 登录成功后，程序在同一个浏览器会话中查询当天的签到状态和当前余额。如果站点确认当天已签到，程序会跳过提交，否则向 `/api/user/checkin` 发起签到请求。
3. 签到后刷新余额并记录奖励。站点返回临时访问令牌时，签到成功或确认当天已签到后会尝试登出，随后关闭浏览器。

遇到人机验证、二次验证或站点安全策略拦截时，程序会提示前往 AnyRouter 网页处理。

### AgentRouter 获取账号
绑定邮箱：
![img_2.png](img_2.png)

## 快速开始

### 本地运行

需要 Go 1.25+。密码模式依赖 Chrome 或 Chromium，可用 `CHECKIN_CHROME_PATH` 指定路径。普通 New API 站点的访问令牌模式直接走 HTTP。

```bash
read -rsp '管理员密码: ' CHECKIN_ADMIN_PASSWORD
export CHECKIN_ADMIN_PASSWORD
go run .
```

访问 `http://127.0.0.1:8080`，使用默认账号 `admin` 和上述密码登录。数据默认保存在当前目录的 `checkin.sqlite3`。

### 下载安装包

[GitHub Releases](https://github.com/githubliangliang/anyrouter_new_checkin/releases) 提供 Debian/Ubuntu（AMD64 / ARM64）`.deb` 与 Windows x64 `.exe`。启动前需设置 `CHECKIN_ADMIN_PASSWORD`。

## 面板功能

![img_3.png](img_3.png)

### 站点与账号

![img_4.png](img_4.png)

- 内置 AnyRouter 与 AgentRouter，支持在「站点配置」添加其他站点（公网模式需先加入[站点白名单](#站点白名单)）；删除站点前需先移除关联账号。
- 编辑账号时凭据留空保留原值；已有历史 Session Cookie 账号仍可查看与编辑。
- 遇到 Turnstile、二次验证或安全策略拦截时自动停止并提示前往网页处理。

### 签到与额度

- **手动 / 批量签到**：支持单账号触发或勾选批量执行，返回成功、失败与跳过统计。
- **自动签到**：按北京时间每日定时执行已启用账号，服务重启后自动补跑到期任务。
- **额度统计**：记录当前余额与签到奖励（按 500,000 点 = $1 折算）；接口未返回奖励时自动按余额与消耗推算增量。

### 代理、通知与日志

- **代理**：在「代理设置」配置共享代理并按账号启用。HTTP 请求支持 `http`/`https`/`socks5`/`socks5h`；浏览器登录支持 HTTP/HTTPS 代理认证，SOCKS5 仅支持无认证代理。公网模式需先在 `service.env` 设置 `CHECKIN_PROXY_URL`。
- **钉钉通知**：在「自动签到 → 钉钉机器人」填入 Webhook（公网限官方域名 `https://oapi.dingtalk.com/robot/send`）与可选加签密钥，自动或批量签到完成后发送汇总（关键词可填 `AnyRouter`）。
- **日志与外观**：「签到日志」默认保留 30 天（`0` 为永久）；支持自适应布局及明暗主题切换。

## AI 一键安装

将以下提示词发给支持终端操作的 AI 助手（Claude Code、Codex、Cursor、Antigravity 等）：

```text
请帮我安装并部署 new_checkin（https://github.com/githubliangliang/anyrouter_new_checkin）：

1. 先检查当前系统、架构与权限，询问我要「本地运行」还是「Linux VPS 公网部署」（VPS 需确认访问域名及是否启用 Cloudflare Access）。
2. 如需签到 AnyRouter / AgentRouter，安装 Chrome 或 Chromium 并验证服务用户可无头启动；非默认路径时配置 CHECKIN_CHROME_PATH。
3. 优先从 GitHub Releases 下载对应架构安装包，或使用 Go 1.25+ 编译（CGO_ENABLED=0 go build -trimpath -o new_checkin .）。
4. 按 README.md 和 deploy/new-checkin.service 完成配置：仅监听回环地址（127.0.0.1:8080）；VPS 模式创建系统用户 new-checkin、700 权限数据/配置目录、600 权限的 admin-password（>=16 字节）与 data-key（32 字节 Base64），配置 service.env 与 systemd；不要覆盖已有 checkin.sqlite3 与 data-key。
5. 启动并验证服务状态、端口监听及 /login 响应，最后输出访问方式、配置路径和查看管理员密码的命令（勿打印明文密钥）。
```

## VPS 部署

以下以 Linux、systemd、目录 `/opt/new_checkin` 和端口 `8080` 为例。

### 部署注意事项

- **浏览器依赖**：AnyRouter / AgentRouter 密码签到需提前安装 Chrome 或 Chromium，并确保 `new-checkin` 用户可无头运行；`deploy/release-vps.sh` 仅替换二进制，不装浏览器。
- **AnyRouter 限制**：`https://anyrouter.top` 存在边缘安全拦截，纯 HTTP 访问令牌模式不可用，需使用浏览器 + 账号密码。
- **公网安全**：仅监听回环地址，须经 HTTPS 反代或 Tunnel 转发并透传 `Host`；公网模式要求管理员密码 ≥ 16 字节并配置 `CHECKIN_DATA_KEY_FILE`，默认开启 Cloudflare Access 校验。
- **目录权限**：unit 默认启用 `ProtectHome=yes` 与 `ProtectSystem=strict`，建议部署在 `/opt/new_checkin` 等非 `/home` 且服务用户只读目录。
- **白名单与代理**：新增站点或代理前须先更新 `service.env` 并重启；浏览器登录不支持带认证的 SOCKS5 代理。
- **密钥与升级**：`data-key` 请与数据库备份分开保管，迁移加密库时复用原密钥；升级前先备份数据库（脚本回滚仅恢复二进制）。服务重启后需重新登录网页。

### 构建与安装

```bash
cd /opt/new_checkin
go build -trimpath -o new_checkin .

id new-checkin >/dev/null 2>&1 || sudo useradd --system --user-group --home-dir /var/lib/new-checkin --shell /usr/sbin/nologin new-checkin
sudo install -d -m 0700 -o new-checkin -g new-checkin /var/lib/new-checkin
sudo install -d -m 0700 /etc/new-checkin
sudo install -m 0600 deploy/service.env.example /etc/new-checkin/service.env
sudo sh -c 'umask 077; set -C; openssl rand -hex 24 > /etc/new-checkin/admin-password'
sudo sh -c 'umask 077; set -C; openssl rand -base64 32 > /etc/new-checkin/data-key'
sudoedit /etc/new-checkin/service.env

sudo install -m 0644 deploy/new-checkin.service /etc/systemd/system/new-checkin.service
sudo systemctl daemon-reload
```

> 迁移已加密数据库时，请将原密钥放入 `/etc/new-checkin/data-key`，跳过生成命令。

### 启动并验证

```bash
sudo systemctl enable --now new-checkin
sudo systemctl is-active new-checkin
ss -ltn 'sport = :8080'
```

默认管理员为 `admin`，可通过 `sudo cat /etc/new-checkin/admin-password` 查看密码。

### 站点白名单

公网模式仅允许访问白名单中的 HTTPS 站点，新增时编辑 `/etc/new-checkin/service.env` 并重启服务：

```ini
CHECKIN_ALLOWED_SITE_URLS="https://anyrouter.top https://agentrouter.org https://newapi.example.com"
```

### 常用配置

| 环境变量 | 说明 |
| --- | --- |
| `CHECKIN_ADDR` | 回环监听地址，默认 `127.0.0.1:8080` |
| `CHECKIN_DB` | SQLite 路径，服务模板默认 `/var/lib/new-checkin/checkin.sqlite3` |
| `CHECKIN_ADMIN_USER` | 管理员用户名，默认 `admin` |
| `CHECKIN_ADMIN_PASSWORD_FILE` / `CHECKIN_ADMIN_PASSWORD` | 密码文件（优先）或明文密码（仅本地） |
| `CHECKIN_DATA_KEY_FILE` | 32 字节 Base64 数据密钥文件，公网或加密库必填 |
| `CHECKIN_CHROME_PATH` | Chrome / Chromium 路径，留空自动查找 |
| `CHECKIN_PUBLIC_ORIGIN` / `CHECKIN_REQUIRE_PUBLIC` | 公网 HTTPS 源地址及强制公网开关 |
| `CHECKIN_CF_ACCESS_REQUIRED` | 是否校验 Cloudflare Access，默认开启，设为 `0` 关闭 |
| `CHECKIN_CF_ACCESS_TEAM` / `CHECKIN_CF_ACCESS_AUD` | Cloudflare Access 团队名与应用 Audience |
| `CHECKIN_ALLOWED_SITE_URLS` | 公网站点白名单（空格分隔） |
| `CHECKIN_PROXY_URL` | 初始共享代理及公网出站代理白名单 |
