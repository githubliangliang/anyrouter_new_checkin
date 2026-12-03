# new_checkin 签到面板

## 支持站点

| 站点或签到类型 | 账号凭据 |
| --- | --- |
| AnyRouter（最新版） | 仅支持用户名或邮箱 + 密码 |
| AgentRouter | 邮箱 + 密码 |
| New API（访问令牌） | 访问令牌。站点要求时，启用必填 `New-Api-User` 并在账号中填写 |

### anyrouter获取账号
设置密码
![img.png](img.png)
登录用户名
![img_1.png](img_1.png)

### agentrouter获取账号
绑定邮箱
![img_2.png](img_2.png)

## 项目简介

Go 提供 Web 服务和调度，HTML 页面用于管理站点和签到账号。SQLite 保存账号、额度、签到结果、时间表和通知设置。面板使用一个管理员账号。

## 本地启动

需要 Go 1.25 或更新版本。AnyRouter 和 AgentRouter 的密码登录使用 Chrome 或 Chromium，可用 `CHECKIN_CHROME_PATH` 指定可执行文件。New API 的访问令牌签到由 Go 直接发起 HTTP 请求。

从仓库根目录运行以下命令。

```bash
read -rsp '管理员密码: ' CHECKIN_ADMIN_PASSWORD
export CHECKIN_ADMIN_PASSWORD
go run .
```

打开 `http://127.0.0.1:8080`，用默认用户名 `admin` 和刚才设置的密码登录。本地数据库默认是当前工作目录的 `checkin.sqlite3`。面板只监听回环 IP，公网访问由 HTTPS 反向代理或 Tunnel 提供。

## 下载与发布

[GitHub Releases](https://github.com/githubliangliang/new_checkin/releases) 提供 Debian/Ubuntu 的 AMD64 和 ARM64 `.deb`，以及 Windows x64 的 `.exe`。安装 `.deb` 后可运行 `new_checkin`。运行前需设置 `CHECKIN_ADMIN_PASSWORD`，密码签到仍需要 Chrome 或 Chromium。

推送形如 `v0.0.1` 的版本标签，GitHub Actions 会自动构建并将安装包上传到对应的 Release。

```bash
git tag v0.0.1
git push origin v0.0.1
```

## 面板功能

### 站点与账号

新数据库内置 AnyRouter 和 AgentRouter。AnyRouter 通过站点的 `/sign-in` 表单登录，在同一个浏览器会话中查询签到状态、提交签到并刷新余额。收到 New API 的临时访问令牌时，完成后会调用登出接口。在「站点配置」添加其他站点时，填写基础地址和签到类型。公网部署需先[批准站点地址](#站点白名单)。更改站点地址后，关联账号会在下次签到时使用新地址。删除站点前，先移除关联账号。

在「账号列表」添加账号。已有 Session Cookie 账号仍可查看和编辑。编辑时，密码、Cookie 或令牌留空会保留原值。账号状态独立于每日时间表，新账号默认启用。浏览器只在配置的站点填表和提交。遇到 Turnstile、二次验证或站点安全策略拦截时，面板会停止该次签到并提示前往站点页面。

### 签到与额度

- **手动签到**在账号行点击「签到」。
- **批量签到**勾选要处理的账号或使用「全选」，再点「批量签到」。任务依次处理，完成后显示成功、失败和跳过数量。
- **自动签到**勾选「每日为已启用的账号签到」，按北京时间设置时间并保存。停用账号会从后续定时任务和自动汇总中排除，仍可手动或批量签到。服务保持运行时按日执行，重启后会补跑一轮已到期的任务。
- **当前额度**显示最近一次查到的剩余额度。暂时查不到时保留上次读数。
- **签到获取额度**显示最近一次有记录的签到奖励。站点未返回奖励时，面板尝试用签到前后的余额和累计消耗计算增量。重复签到会保留已有奖励，缺少奖励数据的旧记录显示「暂无记录」。额度按每 500,000 点折合 $1 展示。

面板根据 AnyRouter 返回的 `success` 判断签到结果。若响应缺少该值，数字 `ret: 1` 或 `code: 0` 也可确认签到成功。站点要求人机验证或拦截请求时，该次自动签到会停止，请到站点页面完成签到。

### 代理

在账号列表下方的「代理设置」填写共享代理地址，再在需要走代理的账号里勾选「启用代理」。Go 的 HTTP 请求支持 `http`、`https`、`socks5` 和 `socks5h`。邮箱登录支持 HTTP/HTTPS 代理认证。Chromium 的 SOCKS5 登录路径使用无认证代理。

公网部署先在 `service.env` 设置 `CHECKIN_PROXY_URL` 并重启，再在页面保存相同的地址。首次创建代理设置时会读取该变量，已有代理配置通过面板更新。启用了代理的账号在共享地址为空时会记录配置缺失。

### 钉钉通知

在「自动签到 → 钉钉机器人」粘贴完整 Webhook，按需填写加签密钥，然后点击「保存通知设置」，确认页面显示「已配置」。公网模式使用官方机器人地址 `https://oapi.dingtalk.com/robot/send?access_token=…`。

已配置 Webhook 时，有结果的自动或批量签到会在完成后发送一条汇总。使用关键词校验时可填 `AnyRouter`。通知包含统计、账号结果和可用的额度信息，通知错误可在服务日志里查看。

### 日志与外观

「签到日志」记录手动、批量和自动签到的结果。日志默认保留 30 天，填 `0` 永久保留。缩短期限会立即清理已到期的数据，服务也会定期清理。账号删除后，历史日志保留至到期。

桌面端使用左侧导航和全宽内容区，手机窄屏改用顶部导航。亮色和暗色默认跟随系统，手动选择会保存在当前浏览器。

## VPS 部署

以下以 Linux、systemd、仓库目录 `/opt/new_checkin` 和面板端口 `8080` 为例。已有部署可用 `sudo systemctl cat new-checkin` 核对实际二进制、配置文件和端口。代码目录和父目录需要允许服务用户读取及进入，代码由部署用户维护。

### 构建并安装服务

编译前准备好 Go。使用邮箱密码登录时，安装 Chrome 或 Chromium，并确认服务用户可以启动无头浏览器。自定义安装路径可在 `service.env` 配置。

```bash
cd /opt/new_checkin
go build -trimpath -o new_checkin .
```

以下初始化命令用于首次安装。迁移已加密数据库时，把原加密密钥安装到 `/etc/new-checkin/data-key`，跳过生成数据密钥的命令。

```bash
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

在启动前填写公开域名，并按所选入口配置下面的选项。公网模式要求至少 16 字节的管理员密码和数据密钥，默认还校验 Cloudflare Access JWT。systemd 样例通过 `LoadCredential` 把密码和密钥交给服务。

### Nginx 直接提供 HTTPS

让 DNS 指向 VPS，为域名配置受信任的 TLS 证书。设置与访问地址一致的 `CHECKIN_PUBLIC_ORIGIN`，并显式设为直连模式。

```ini
CHECKIN_PUBLIC_ORIGIN=https://checkin.example.com
CHECKIN_CF_ACCESS_REQUIRED=0
```

Nginx 保留请求的公开 `Host`，向回环端口反代。证书路径和回环端口按实际部署填写。

```nginx
server {
    listen 443 ssl;
    server_name checkin.example.com;

    ssl_certificate /etc/letsencrypt/live/checkin.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/checkin.example.com/privkey.pem;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_read_timeout 3600s;
    }
}
```

启用站点配置后执行 `sudo nginx -t && sudo systemctl reload nginx`。向所需来源开放 HTTPS 入口，Go 后端端口留在回环地址。此模式继续使用 Secure Cookie、来源校验、登录限速、凭据加密和出站白名单。

### Cloudflare Tunnel 与 Access

为公开域名创建 Access 自托管应用，按需限制访问账号，再填写 `CHECKIN_PUBLIC_ORIGIN`、`CHECKIN_CF_ACCESS_TEAM` 和 `CHECKIN_CF_ACCESS_AUD`。保留默认的 Access 校验。Tunnel 路由指向 `http://127.0.0.1:8080`，源站请求保留公开域名的 `Host`。

完整步骤见 [HTTPS 部署说明](deploy/README.md)，也可查看 [Tunnel 模板](deploy/cloudflared.yml.example) 和 [橙云 Nginx 模板](deploy/nginx.conf.example)。

### 启动并验证

公开地址和访问入口配置好后，启动服务并检查监听状态。

```bash
sudo systemctl enable --now new-checkin
sudo systemctl is-active new-checkin
ss -ltn 'sport = :8080'
```

检查 Go 服务监听在配置的回环地址，再从浏览器访问公开的 HTTPS 域名。管理员用户名默认为 `admin`，可在 VPS 的终端用 `sudo cat /etc/new-checkin/admin-password` 查看首次安装生成的密码。

### 站点白名单

公网模式用白名单保护签到凭据的出站目的地。面板会校验站点保存和实际签到使用的地址。新增站点时，用 `sudoedit /etc/new-checkin/service.env` 追加对应的 HTTPS 基础地址，继续保留已有条目。

```ini
CHECKIN_ALLOWED_SITE_URLS="https://anyrouter.top https://agentrouter.org https://newapi.example.com"
```

地址以空格分隔，按完整基础地址匹配。修改后执行 `sudo systemctl restart new-checkin`，重新登录面板，在「站点配置」提交同一地址。

### 常用配置

| 环境变量 | 说明 |
| --- | --- |
| `CHECKIN_ADDR` | 回环监听地址，默认 `127.0.0.1:8080` |
| `CHECKIN_DB` | SQLite 路径。程序默认使用工作目录下的 `checkin.sqlite3`，服务模板使用 `/var/lib/new-checkin/checkin.sqlite3` |
| `CHECKIN_ADMIN_USER` | 管理员用户名，默认 `admin` |
| `CHECKIN_ADMIN_PASSWORD_FILE`、`CHECKIN_ADMIN_PASSWORD` | 前者读取密码文件并优先。后者适用于本地临时启动 |
| `CHECKIN_DATA_KEY_FILE` | 含 Base64 编码的 32 字节密钥的文件。公网运行或打开已加密数据库时需要 |
| `CHECKIN_CHROME_PATH` | 密码登录使用的 Chrome 或 Chromium 路径。留空时由 chromedp 查找系统浏览器 |
| `CHECKIN_PUBLIC_ORIGIN`、`CHECKIN_REQUIRE_PUBLIC` | HTTPS 公开地址。服务模板设置 `CHECKIN_REQUIRE_PUBLIC=1`，防止漏配公开地址时以本地模式启动 |
| `CHECKIN_CF_ACCESS_REQUIRED` | 默认为 Access 校验。Nginx 直连部署时设置为 `0` |
| `CHECKIN_CF_ACCESS_TEAM`、`CHECKIN_CF_ACCESS_AUD` | Access 团队短名称与应用的 Audience |
| `CHECKIN_ALLOWED_SITE_URLS` | 公网模式的站点白名单，默认为 AnyRouter 和 AgentRouter |
| `CHECKIN_PROXY_URL` | 初始共享代理地址，同时作为公网模式下批准的出站代理 |

## 运维

### 服务与日志

```bash
sudo systemctl is-active new-checkin
sudo systemctl show new-checkin -p ExecStart -p EnvironmentFiles
sudo journalctl -u new-checkin -n 80 --no-pager
sudo journalctl -u new-checkin -f
```

修改 `service.env` 后重启服务。修改 systemd 单元本身时，先执行 `sudo systemctl daemon-reload` 再重启。重启后网页需要重新登录。部署完成后检查实际监听端口和公开 HTTPS 登录页，再选择一个账号验证签到流程。

### 备份与恢复

备份 SQLite 时使用 `sqlite3` 的在线备份命令。以下使用 systemd 模板的默认路径。

```bash
backup_dir="/var/backups/new-checkin/$(date +%Y%m%d-%H%M%S)"
sudo install -d -m 0700 "$backup_dir"
sudo sh -c 'umask 077; sqlite3 -cmd ".timeout 5000" "$1" ".backup $2/checkin.sqlite3"' sh /var/lib/new-checkin/checkin.sqlite3 "$backup_dir"
sudo sqlite3 "$backup_dir/checkin.sqlite3" 'PRAGMA quick_check;'
sudo install -m 0600 /etc/new-checkin/service.env "$backup_dir/service.env"
sudo install -m 0700 /opt/new_checkin/new_checkin "$backup_dir/new_checkin"
```

首次启用加密密钥时，服务会加密账号密码、Cookie、令牌、代理地址和钉钉凭据。数据库里的账号名、邮箱、额度和日志仍需靠文件权限及备份保护。安全保存原 `data-key`，并与数据库备份分开保管。加密前的备份可能含明文凭据。

恢复前检查备份的 `PRAGMA quick_check;` 返回 `ok`，并准备与备份匹配的数据密钥。把下方的 `backup_dir` 换成已检查的备份目录。

```bash
backup_dir=/var/backups/new-checkin/20260101-120000
db=/var/lib/new-checkin/checkin.sqlite3
saved="/var/lib/new-checkin/before-restore-$(date +%Y%m%d-%H%M%S)"
sudo test -f "$backup_dir/checkin.sqlite3" &&
sudo systemctl stop new-checkin &&
sudo install -d -m 0700 "$saved" &&
(
  set -e
  for suffix in '' -wal -shm -journal; do
    if sudo test -e "$db$suffix"; then
      sudo mv -- "$db$suffix" "$saved/"
    fi
  done
  sudo install -m 0600 -o new-checkin -g new-checkin "$backup_dir/checkin.sqlite3" "$db"
  sudo systemctl start new-checkin
  sudo systemctl is-active new-checkin
)
```

如需恢复 `service.env` 或迁移到新主机，先检查公开域名、代理和站点白名单，再启动服务。恢复后检查账号、时间表和日志。

### 升级

从本机构建并发布到已有 VPS，可用[远程发布脚本](deploy/README.md#从本机发布到-vps)。

升级前备份数据库、配置和当前二进制，核对实际 `ExecStart`，再编译新二进制。以仓库目录中的部署为例。

```bash
cd /opt/new_checkin
go test ./... &&
go build -trimpath -o new_checkin.next . &&
mv -f new_checkin.next new_checkin &&
sudo systemctl restart new-checkin &&
sudo systemctl is-active new-checkin
```

服务在启动时执行 SQLite 迁移。升级后验证登录、账号列表、站点配置和日志。回退时优先使用与旧二进制配套的升级前数据库备份，并保留升级后的数据库副本。

### 常见问题

| 现象 | 检查方法 |
| --- | --- |
| 「此站点基础地址未获 VPS 批准」 | 按[站点白名单](#站点白名单)追加地址，重启服务后再保存 |
| HTTPS 入口返回 `502` | 检查服务状态和启动日志，核对反代上游与 `CHECKIN_ADDR` |
| 返回 `421` 或提示「请求来源无效」 | 用 `CHECKIN_PUBLIC_ORIGIN` 配置的 HTTPS 域名访问，确认反代保留公开 `Host`，并保留面板的 `Referrer-Policy: same-origin` |
| 启用 Access 时返回 `403` | 核对团队、Audience、应用域名及反代传递的 JWT |
| 账号使用代理后失败 | 核对 `CHECKIN_PROXY_URL` 与面板代理地址，检查 VPS 到代理的连通性。邮箱登录需要代理认证时使用 HTTP/HTTPS 代理 |
| 签到成功但钉钉无消息 | 确认 Webhook 已保存，并检查自动或批量签到是否完成。查看服务日志里的「钉钉通知发送失败」，核对关键词 `AnyRouter` 和机器人的加签配置 |
| 浏览器签到失败 | 核对 `CHECKIN_CHROME_PATH`、浏览器运行依赖，以及服务用户启动无头浏览器所需的权限 |
| 服务提示数据库已加密或密钥不匹配 | 恢复与该数据库配套的原 `data-key`，并检查 systemd 的凭据文件路径 |
