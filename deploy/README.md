# HTTPS 公网部署

面板使用回环地址。公网模式默认先校验 Cloudflare Access 的签名、签发方、应用 AUD 和过期时间，再要求面板管理员登录。会话 Cookie 通过 HTTPS 传输，登录错误累计五次后需等当前五分钟窗口结束。

## 配置 Cloudflare Access

在 Zero Trust 创建覆盖整个 `checkin.example.com` 的 Self-hosted Access 应用。只允许你的邮箱或身份组访问，并在身份提供商启用 MFA。应用策略保持默认拒绝，避免给面板路径设置 Bypass。记下团队子域名和该应用的 AUD 值。 [配置 Self-hosted 应用](https://developers.cloudflare.com/cloudflare-one/access-controls/applications/http-apps/self-hosted-public-app/) · [验证 Access JWT](https://developers.cloudflare.com/cloudflare-one/identity/authorization-cookie/validating-json/)

启用 Cloudflare 的 HTTPS 跳转，确保面板域名没有 Cache Everything 或其他覆盖 `Cache-Control: no-store` 的缓存规则。

## 安装面板

以下命令假设代码已部署到 `/opt/new_checkin`，并已安装 Go 1.25+。使用邮箱密码登录时，安装 Chrome 或 Chromium，并确认服务用户可以启动无头浏览器。必要时用 `CHECKIN_CHROME_PATH` 指定路径。将安装目录及代码维护在服务用户不可写的位置。

```bash
cd /opt/new_checkin
go build -o new_checkin .

sudo useradd --system --user-group --home-dir /var/lib/new-checkin --shell /usr/sbin/nologin new-checkin
sudo install -d -m 700 -o new-checkin -g new-checkin /var/lib/new-checkin
sudo install -d -m 700 /etc/new-checkin
sudo install -m 600 deploy/service.env.example /etc/new-checkin/service.env
sudoedit /etc/new-checkin/service.env

sudo sh -c 'umask 077; set -C; openssl rand -hex 24 > /etc/new-checkin/admin-password'
sudo sh -c 'umask 077; set -C; openssl rand -base64 32 > /etc/new-checkin/data-key'
sudo install -m 644 deploy/new-checkin.service /etc/systemd/system/new-checkin.service
sudo systemctl daemon-reload
sudo systemctl enable --now new-checkin
```

`service.env` 中填写实际域名、团队和 AUD。站点地址由 VPS 配置批准，可在 `CHECKIN_ALLOWED_SITE_URLS` 中加入自定义 HTTPS 基础地址，以空格分隔并保留要使用的默认站点。若需要签到代理，在 `service.env` 设置可信的 `CHECKIN_PROXY_URL`，再在面板配置相同地址并勾选使用它的账号。面板的钉钉通知使用官方 `https://oapi.dingtalk.com/robot/send` Webhook。

如需迁移 SQLite 数据，在执行最后的启动命令前停止源面板，使用一致的数据库副本，安装到 VPS 的 `/var/lib/new-checkin/checkin.sqlite3`，属主设为 `new-checkin`、权限设为 `600`。首次启用密钥会加密原来的密码、Cookie、令牌、代理地址、Webhook 和加签密钥。已加密的数据库需使用原密钥文件，跳过重新生成 `data-key` 的命令。保管同一份密钥并与备份分开存放。账号名、邮箱、额度和日志仍依靠文件权限及备份保护。迁移前生成的备份可能含明文凭据。

## 从本机发布到 VPS

首次安装完成后，在本机创建 `deploy/release-vps.local.sh`。将以下示例替换成 SSH 目标和 VPS 上实际部署的二进制绝对路径。SSH 目标也可以使用 `~/.ssh/config` 中配置的别名。Git 会忽略此文件。

```bash
destination='deploy@vps.example.com'
binary='/opt/new_checkin/new_checkin'
```

本机需要 Go、Bash 和 OpenSSH，VPS 需要 systemd、`curl`、`flock` 和非交互 sudo 权限。确认 SSH 主机密钥后，在仓库根目录直接运行脚本。

```bash
bash deploy/release-vps.sh
```

脚本识别 VPS 的 x86-64 或 ARM64 架构，本地构建 Linux 二进制，经 SSH 上传并校验 SHA-256。旧二进制备份在 `/var/backups/new-checkin/release-*`，随后脚本替换部署文件并重启 `new-checkin.service`。启动或回环登录页检查失败时，脚本尝试恢复旧二进制。重启后，网页需要重新登录。

涉及 SQLite 迁移的版本，发布前先按[备份与恢复](../README.md#备份与恢复)备份数据库。脚本的自动回滚范围是二进制。

## 连接云端入口

### Cloudflare Tunnel

将 Tunnel 的公开域名设置为同一个 Access 应用域名，服务地址为 `http://127.0.0.1:8080`，并保留公开 Host。使用本地管理的 Tunnel 时，可以参考 `cloudflared.yml.example`。VPS 无需为面板开放 `80`、`443` 或 `8080` 入站。 [Tunnel 说明](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/) · [源站 Host 参数](https://developers.cloudflare.com/cloudflare-one/networks/connectors/cloudflare-tunnel/configure-tunnels/origin-parameters/)

### 已有橙云 A 或 AAAA 记录

使用 `nginx.conf.example` 给源站提供 HTTPS。Cloudflare SSL/TLS 模式选择 **Full (strict)**。为对应站点启用 Authenticated Origin Pulls，在 Nginx 配置匹配的客户端证书 CA，证书路径按实际安装修改。VPS 和云防火墙只允许 Cloudflare 的官方 IPv4、IPv6 网段入站 `443`，SSH 走你自己的管理规则，面板端口保留为回环。 [Full (strict)](https://developers.cloudflare.com/ssl/origin-configuration/ssl-modes/full-strict/) · [Authenticated Origin Pulls](https://developers.cloudflare.com/ssl/origin-configuration/authenticated-origin-pull/) · [Cloudflare IP 范围](https://www.cloudflare.com/ips/)

### Nginx 直接提供 HTTPS

将 DNS 指向 VPS，使用该域名的受信任证书配置 Nginx。`proxy_pass` 指向面板的回环地址，并设置 `proxy_set_header Host $host`。在 `service.env` 中填写对应的 `CHECKIN_PUBLIC_ORIGIN=https://checkin.example.com`，设置 `CHECKIN_CF_ACCESS_REQUIRED=0`，重启服务后可通过管理员账号登录。此方式仍使用 Secure Cookie、来源校验、登录限速、凭据加密和出站地址白名单。

## 部署后验证

- 从 VPS 检查面板只监听 `127.0.0.1:8080`，并确认 `journalctl -u new-checkin` 没有启动错误。
- 用隐私窗口访问域名，确认进入预期的登录页。使用 Cloudflare Access 时，VPS 内部没带 Access JWT 的请求应返回 `403`，并应确认无法绕过 Cloudflare 直连源站。
- 登录面板后，用自己的账号检查一次手动签到。
