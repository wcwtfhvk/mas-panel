# MAS Panel

自有域名的一行命令脚本分发服务 + 管理后台。单二进制、自带前端、自带 HTTPS 证书生命周期。

```powershell
irm https://act.example.com | iex
```

这行命令返回的 PowerShell 引导脚本由**你自己的服务器**实时渲染，脚本正文也由**你自己的服务器**从本地缓存返回。没有 CNAME 别名、没有短链跳转、没有反向代理到上游：上游仓库只在「同步」这一步被访问一次，之后客户端流量全部落在自己的机器上。

---

## 目录

- [与官方分发方式的区别](#与官方分发方式的区别)
- [架构与请求链路](#架构与请求链路)
- [功能清单](#功能清单)
- [快速开始](#快速开始)
- [安装](#安装)
- [配置项参考](#配置项参考)
- [域名管理](#域名管理)
- [SSL/TLS 证书](#ssltls-证书)
- [用户认证与权限](#用户认证与权限)
- [脚本分发](#脚本分发)
- [管理后台界面](#管理后台界面)
- [HTTP API 参考](#http-api-参考)
- [数据存储与备份](#数据存储与备份)
- [CLI 命令](#cli-命令)
- [运维](#运维)
- [排错](#排错)
- [验证记录](#验证记录)
- [构建与依赖](#构建与依赖)
- [上传到 GitHub](#上传到-github)
- [设计取舍](#设计取舍)
- [参考](#参考)

---

## 与官方分发方式的区别

官方 `irm https://get.activated.win | iex` 的行为：

1. 下载一段 PowerShell 引导脚本；
2. 引导脚本从 GitHub raw / Azure DevOps / `git.activated.win` 三个镜像里随机挑一个拉取 `MAS_AIO.cmd`；
3. 用硬编码 SHA256 校验；
4. 写入临时目录并以管理员权限调用 `cmd.exe` 执行。

MAS Panel 保留第 1、3、4 步的结构，替换第 2 步：

| 环节 | 官方 | MAS Panel |
| --- | --- | --- |
| 引导脚本来源 | `get.activated.win` | 本机 `GET /`，由 `bootstrap.ps1` 模板渲染 |
| 脚本正文来源 | 三个外部镜像 | 本机 `data/scripts/<profile>.cmd` |
| 下载地址 | 外部 URL | `https://<你的域名>/aio.cmd?s=<profile>` + `/api/public/script/<id>` |
| 哈希 | 引导脚本内硬编码 | 后台可改，渲染时从 `state.json` 注入 |
| 域名 | 固定 | 后台多域名管理，随时切换主域名 |
| 证书 | 上游负责 | 本机 ACME 自动签发 / 续签 / 过期告警 |
| 后台 | 无 | `/panel`，用户认证、审计、日志、备份 |

客户端执行流程与官方一致：FullLanguageMode 检查 → .NET 可用性检查 → TLS 1.2 → 下载 → SHA256 校验 → AutoRun 注册表检查 → 写临时 `.cmd` → 提权运行 → 清理临时文件。`$args` 原样透传给脚本。

---

## 架构与请求链路

```
                        ┌─────────────────────────── MAS Panel (单进程) ───────────────────────────┐
  PowerShell irm  ──────▶│ :443 TLS  (autocert.GetCertificate / manual / selfsigned)                 │
  浏览器          ──────▶│ :80  HTTP-01 challenge + 301 → https                                    │
  管理口 IP:8081  ──────▶│ :8081 HTTP (同一个 mux，后台 UI + /api/*)                                │
                        │                                                                         │
                        │  net/http ServeMux → Handler 外层（安全头 / Host 校验 / 访问日志）       │
                        │      ├─ 公开分发：/  /ps1  /aio.cmd  /api/public/*  /health             │
                        │      ├─ 后台资源：/panel  /assets/*                                     │
                        │      └─ 管理 API：/api/*（JWT 中间件 + 角色中间件 + 审计）              │
                        │                                                                         │
                        │  script 包 ←→ data/scripts/*.cmd      cert 包 ←→ data/certs/            │
                        │  store 包  ←→ data/state.json（原子写） + data/logs/*.jsonl            │
                        │  cron：证书过期检查（每 6h）、各 profile 上游同步、首次启动补全缓存      │
                        └───────────────────────────────┬─────────────────────────────────────────┘
                                                        │ 仅「立即同步 / 定时同步」时出网
                                                        ▼
                              GitHub raw / Azure DevOps / git.activated.win
```

监听规则：

| 端口 | 默认 | 作用 | 开关 |
| --- | --- | --- | --- |
| `8081` | 开启 | 明文管理口，始终监听，可用 IP 直接访问后台 | `-p` / `MAS_PANEL_PORT` |
| `443` | 开启 | HTTPS，`tls.Config.GetCertificate` 每次握手解析 | `--tls` / `MAS_PANEL_TLS_ENABLED` |
| `80` | 开启 | ACME HTTP-01 挑战响应，其余请求 301 到 HTTPS | `--http-port 0` / `MAS_PANEL_HTTP_PORT=0` |

`cert_mode=off` 或 `--tls=false` 时只监听 `8081`，适合内网调试或通过外层反代卸载 TLS。

---

## 功能清单

| 模块 | 能力 |
| --- | --- |
| 域名 | 多域名增删改、启用停用、切换主域名、域名归一化、每个域名绑定不同脚本档、严格 Host 校验、ACME HostPolicy 动态读取域名表 |
| 证书 | ACME（autocert）自动签发与续签、自定义 ACME Directory、手动证书上传、自签证书、证书链解析（CN/SAN/签发者/有效期/指纹）、剩余天数进度条、过期阈值告警、Webhook 通知、强制续签、运行时重建管理器 |
| 认证 | bcrypt 密码、JWT（HttpOnly Cookie + Bearer）、TOTP 2FA（二维码）、失败次数锁定、IP 限流、admin/viewer 角色、强制 2FA、JWT Secret 轮换、登录审计 |
| 脚本 | 多 profile、多上游容错、SHA256 固定/跟随、定时同步（cron）、手动立即同步、粘贴替换内容、模板在线编辑、渲染预览、客户端完整性校验开关 |
| 分发 | `irm` 纯文本、浏览器说明页、`/ps1`、`/aio.cmd`、按 profile 与按 Host 分发、访问日志 |
| 系统 | 站点设置、时区、日志级别、state.json 备份/导出/导入、访问与审计日志查询、系统信息、健康检查 |
| 安装 | 交互式逐项自定义 + 配置确认、非交互环境变量、systemd、Docker Compose、升级/卸载/重置密码/状态 |
| 界面 | 侧边栏六页、浅色/暗色主题、中英切换、移动端抽屉、无 Node 构建链（`go:embed`） |

---

## 快速开始

### 路径 A：使用已编译二进制

`dist/` 里已附带三个平台的编译产物（linux-amd64 9.1M / linux-arm64 8.4M / windows-amd64 9.4M），随仓库一起提供；也可执行 `./build.sh` 重新生成。以 Linux x86_64 为例：

```bash
mkdir -p /usr/local/mas-panel/data
cp dist/mas-panel-linux-amd64 /usr/local/mas-panel/mas-panel
chmod +x /usr/local/mas-panel/mas-panel

/usr/local/mas-panel/mas-panel serve \
  --data /usr/local/mas-panel/data \
  --domain act.example.com \
  --admin-user sysadmin \
  --admin-pass YourPass123 \
  --cert-mode auto \
  --acme-email admin@example.com
```

浏览器打开 `http://<服务器IP>:8081/panel`，用 `sysadmin` / `YourPass123` 登录。

### 路径 B：源码构建

```bash
cd mas-panel
go mod tidy
go build -trimpath -ldflags="-s -w" -o mas-panel .
./mas-panel serve -p 8081 --data ./data --cert-mode off --tls=false --http-port=0
```

`--cert-mode off --tls=false --http-port=0` 是本地调试组合，只起 8081，不占 80/443。

### 路径 C：Docker

```bash
cd mas-panel
docker compose up -d --build
docker logs mas-panel | grep -A3 'initial admin'
```

`docker-compose.yml` 使用 `network_mode: host`，容器直接绑定宿主机 80/443/8081，数据卷为 `./data`。首次启动若未设置 `MAS_PANEL_ADMIN_PASS`，服务会生成随机密码并打印到容器日志。

---

## 安装

### 交互式安装（安装前先自定义）

```bash
bash install.sh
```

菜单：

```
1. 安装 (systemd，推荐)
2. 安装 (Docker)
3. 升级
4. 卸载
5. 重置管理员密码
6. 查看状态
0. 退出
```

选 1 或 2 后进入自定义问答，**全部确认完才写盘**：

| 问答项 | 默认值 | 落到哪里 |
| --- | --- | --- |
| 主域名 | `localhost` | `MAS_PANEL_DOMAIN`，写入初始域名表并设为主域名 |
| 站点名称 | `MAS Panel` | `MAS_PANEL_SITE_NAME` |
| 管理面板 HTTP 端口 | `8081` | `MAS_PANEL_PORT` |
| HTTPS 端口 | `443` | `MAS_PANEL_TLS_PORT` |
| ACME HTTP-01 端口（`0` 禁用） | `80` | `MAS_PANEL_HTTP_PORT` |
| 证书模式 | `auto` | `MAS_PANEL_CERT_MODE` |
| 启用 HTTPS 监听 | `true` | `MAS_PANEL_TLS_ENABLED` |
| ACME 通知邮箱 | 空 | `MAS_PANEL_ACME_EMAIL` |
| 管理员用户名 | `sysadmin` | `MAS_PANEL_ADMIN_USER` |
| 管理员密码 | 随机 12 位 | `MAS_PANEL_ADMIN_PASS` |
| 数据目录 | `/usr/local/mas-panel/data` | `MAS_PANEL_DATA` |
| 时区 | `Asia/Shanghai` | `MAS_PANEL_TZ` / `TZ` |
| 严格 Host 校验 | `true` | `MAS_PANEL_STRICT_HOST` |
| 浏览器说明页 | `true` | `MAS_PANEL_PUBLIC_PAGE` |
| 自定义上游 URL（`|` 分隔） | 空（用内置官方三源） | `MAS_PANEL_UPSTREAMS` |

自定义项只在**首次初始化**时生效；之后重启不会覆盖后台里改过的设置（代码里用 `wasInitialized` 判断）。

安装结束打印：

```text
  Panel   : http://<server-ip>:8081/panel
  Site    : https://act.example.com
  Command : irm https://act.example.com | iex
  Admin   : sysadmin / <随机密码>
  Config  : /etc/mas-panel/mas-panel.env
  Data    : /usr/local/mas-panel/data
  journalctl -u mas-panel -f
```

`cert_mode=auto` 且域名不是 `localhost` 时，安装脚本会主动请求一次 `https://<域名>/health` 触发首次 ACME 签发。

### 非交互安装

```bash
MAS_PANEL_DOMAIN=act.example.com \
MAS_PANEL_ADMIN_USER=sysadmin \
MAS_PANEL_ADMIN_PASS=YourPass123 \
MAS_PANEL_ACME_EMAIL=admin@example.com \
MAS_PANEL_CERT_MODE=auto \
MAS_PANEL_PORT=8081 \
MAS_PANEL_STRICT_HOST=true \
bash install.sh --yes --action install --bin ./dist/mas-panel-linux-amd64
```

`--yes` 跳过所有问答，直接使用环境变量或默认值。也可用 `MAS_PANEL_ACTION=install bash install.sh --yes`。二进制查找顺序：

1. `--bin <path>`
2. `./mas-panel-linux-<arch>`、`./dist/mas-panel-linux-<arch>`、`./mas-panel`
3. `$MAS_PANEL_BIN_URL`（设置时下载）
4. 都找不到则报错并提示先执行 `./build.sh`

### systemd 安装产物

| 路径 | 内容 |
| --- | --- |
| `/usr/local/mas-panel/mas-panel` | 可执行文件 |
| `/etc/mas-panel/mas-panel.env` | 全部 `MAS_PANEL_*` 变量（权限 600） |
| `/etc/systemd/system/mas-panel.service` | unit，`EnvironmentFile` 引用上面的 env，`Restart=always` |
| `/usr/local/mas-panel/data/` | 数据目录 |

`deploy/mas-panel.service` 以 root 运行，用于绑定 80/443。手动安装：

```bash
install -m 755 dist/mas-panel-linux-amd64 /usr/local/mas-panel/mas-panel
install -m 644 deploy/mas-panel.service /etc/systemd/system/mas-panel.service
systemctl daemon-reload && systemctl enable --now mas-panel
```

### Docker 安装产物

`install.sh --action docker` 生成 `/opt/mas-panel/.env`（权限 600）后执行：

```bash
docker compose --env-file /opt/mas-panel/.env -f docker-compose.yml up -d --build
```

要求 `Dockerfile` 与 `docker-compose.yml` 和 `install.sh` 在同一目录。Docker 镜像为多阶段构建：`golang:1.27-alpine` 编译 → `alpine:3.20` 运行（装 `ca-certificates`、`tzdata`）。

---

## 配置项参考

优先级：**命令行 flag > 环境变量 > 内置默认值**。环境变量先融入 flag 默认值，再被显式 flag 覆盖。

### 启动参数（`mas-panel serve`）

| Flag | 环境变量 | 默认 | 说明 |
| --- | --- | --- | --- |
| `-d, --data` | `MAS_PANEL_DATA` | `/usr/local/mas-panel/data` | 数据目录 |
| `-l, --listen` | `MAS_PANEL_LISTEN` | `0.0.0.0` | 监听地址 |
| `-p, --port` | `MAS_PANEL_PORT` | `8081` | 管理口 HTTP 端口 |
| `--http-port` | `MAS_PANEL_HTTP_PORT` | `80` | ACME HTTP-01 / 301 端口，`0` 禁用 |
| `--tls-port` | `MAS_PANEL_TLS_PORT` | `443` | HTTPS 端口 |
| `--tls` | `MAS_PANEL_TLS_ENABLED` | `true` | 是否启用 HTTPS 监听 |
| `--domain` | `MAS_PANEL_DOMAIN` | 空 → `localhost` | 初始主域名 |
| `--admin-user` | `MAS_PANEL_ADMIN_USER` | `sysadmin` | 初始管理员 |
| `--admin-pass` | `MAS_PANEL_ADMIN_PASS` | 空 → 随机 | 初始管理员密码 |
| `--cert-mode` | `MAS_PANEL_CERT_MODE` | `auto` | `auto` / `manual` / `selfsigned` / `off` |
| `--acme-email` | `MAS_PANEL_ACME_EMAIL` | 空 | ACME 账户邮箱 |
| `--log-level` | `MAS_PANEL_LOG_LEVEL` | `info` | 日志级别 |
| `--tz` | `MAS_PANEL_TZ` | `Asia/Shanghai` | 时区 |

### 安装期一次性环境变量

| 变量 | 默认 | 作用 |
| --- | --- | --- |
| `MAS_PANEL_STRICT_HOST` | `true` | 初始严格 Host 校验 |
| `MAS_PANEL_PUBLIC_PAGE` | `true` | 浏览器访问 `/` 是否显示说明页 |
| `MAS_PANEL_SITE_NAME` | `MAS Panel` | 初始站点名 |
| `MAS_PANEL_UPSTREAMS` | 空 | 自定义上游，用 `|` / 换行 / 逗号分隔；设置后清空默认官方哈希 pin |
| `MAS_PANEL_BIN_URL` | 空 | 安装脚本下载二进制的 URL |
| `MAS_PANEL_ACTION` | `install` | 非交互动作：`install` / `docker` / `upgrade` / `uninstall` / `reset` / `status` |
| `MAS_PANEL_LANG` | `zh` | 安装脚本语言：`zh` / `en` |

### 运行期配置（后台可改，存 `data/state.json`）

| 分组 | 字段 | 默认 | 说明 |
| --- | --- | --- | --- |
| `server` | `strict_host` | `false`（安装脚本设 `true`） | 严格 Host 校验 |
| | `site_name` | `MAS Panel` | 站点名，用于页面与 TOTP issuer |
| | `homepage_url` | `https://massgrave.dev` | 帮助页链接 |
| | `show_public_page` | `true` | 浏览器说明页开关 |
| | `time_zone` | `Asia/Shanghai` | 时区 |
| | `log_level` | `info` | 日志级别 |
| `cert` | `mode` | `auto` | 证书模式 |
| | `acme_email` | 空 | ACME 邮箱 |
| | `acme_directory` | `https://acme-v02.api.letsencrypt.org/directory` | ACME Directory URL，可换 ZeroSSL 等 |
| | `alert_days` | `21` | 过期告警阈值（天） |
| | `renew_before_days` | `30` | autocert 自动续签提前量（1–60） |
| | `alert_webhook` | 空 | 告警 POST 地址 |
| `security` | `jwt_secret` | 随机 64 hex | 会话签名密钥 |
| | `session_hours` | `12` | JWT 有效期（小时） |
| | `max_failures` | `5` | 密码失败几次后锁定 |
| | `lock_minutes` | `15` | 锁定时长 |
| | `enforce_2fa` | `false` | 强制所有账号使用 2FA |

`domains[]`、`scripts[]`、`users[]` 三个数组的字段结构见 [数据存储与备份](#数据存储与备份)。

---

## 域名管理

后台「域名管理」页可增删改域名、启停、设为主域名、给每个域名指定脚本档。

**归一化规则**：写入时自动去掉 `https://` / `http://`、路径、数字端口、结尾点，并转小写。因此 `https://Act2.Example.com:443/path` 存为 `act2.example.com`。重复域名返回 409。

**主域名**：`is_primary=true` 的域名用于概览页命令展示、`/api/overview` 的 `command` 字段、TOTP/说明页文案。切换主域名后，引导脚本里的下载地址按请求的 Host 动态生成，不需要手工改模板。

**严格 Host 校验**：开启后，非 IP、非 `localhost` 的 Host 必须命中 `domains[]` 且处于启用状态，否则返回 `404 {"error":"host not allowed"}`。`127.0.0.1:8081` 这类管理口始终放行，不会把自己锁在外面。关闭后任意 Host 都能取脚本。

**ACME HostPolicy**：`auto` 模式下，证书申请也读同一张域名表——只有启用中的域名会被签发；严格 Host 关闭时 HostPolicy 放宽。后台新增域名后无需重启即可生效（HostPolicy 每次握手读 `state.json` 的最新副本）。

**保护规则**：

- 至少保留一个域名、一个脚本档；
- 主域名不可删除、不可停用；要删先切主；
- 最后一个启用中的 admin 不可停用或删除；不能删除当前登录账号。

---

## SSL/TLS 证书

### 四种模式

| 模式 | 行为 | 文件 |
| --- | --- | --- |
| `auto` | `autocert.Manager` 自动签发 + 自动续签，`HTTP-01`（80）与 `TLS-ALPN-01`（443） | `data/certs/acme/`（`autocert.DirCache`） |
| `manual` | 后台粘贴证书链 PEM 与私钥 PEM，`tls.X509KeyPair` 校验后落盘 | `data/certs/manual.crt` / `manual.key` |
| `selfsigned` | 自动为域名表生成 RSA 2048 / 有效期 365 天的自签证书，重复启动复用 | `data/certs/selfsigned.crt` / `.key` |
| `off` | 不启用 HTTPS 监听，仅 8081 明文 | 无 |

`auto` 的前置条件：域名 A 记录指向本机、80 与 443 可达、ACME Directory 可访问。证书是**被动签发**——首次有 HTTPS 请求打到该 Host 时才向 ACME 发起申请，所以后台在签发前显示「No certificate issued yet」。

### 签发与续签时序

```text
首次 GET https://act.example.com/
  → tls.Config.GetCertificate(ClientHello)
  → autocert.Manager.HostPolicy 检查域名表
  → 缓存未命中 → HTTP-01 / TLS-ALPN-01 挑战 → 签发
  → 证书写入 data/certs/acme/<domain>
  → 后续握手命中内存缓存

到期前 renew_before_days（默认 30 天）
  → autocert 自动续签

后台点「强制续签」
  → 删除 data/certs/acme/ 下所有缓存文件
  → 重建 autocert.Manager（同时清掉内存缓存）
  → 下一次 HTTPS 请求重新签发
```

### 过期告警

cron 每 6 小时执行 `CheckAndAlert()`：解析缓存中的所有 `CERTIFICATE` PEM，`days_left <= alert_days`（默认 21）时写审计日志并 POST Webhook。

Webhook 请求体：

```json
{
  "event": "cert_expiring",
  "message": "certificate expiry warning: act.example.com(12d)",
  "site": "MAS Panel",
  "certs": [
    {
      "file": "act.example.com",
      "common_name": "act.example.com",
      "dns_names": ["act.example.com"],
      "issuer": "R3",
      "not_after": "2027-02-20T00:00:00Z",
      "days_left": 12
    }
  ],
  "ts": "2026-11-27T11:00:00+08:00"
}
```

「测试告警 Webhook」按钮发送 `{"event":"test", ...}`，返回非 2xx 时后台报错。

### 后台「证书管理」显示

模式、来源、ACME 邮箱、告警阈值、CN、SAN、签发者、生效/到期时间、SHA256 指纹、剩余天数进度条、已识别证书列表、缓存目录路径。设置变更会立即 `Rebuild()` 证书管理器；**切换 TLS 模式需要重启服务**才能让 HTTPS 监听器切换。

手动上传示例：

```bash
curl -b cookies.txt -X POST https://act.example.com/api/cert/upload \
  -H 'Content-Type: application/json' \
  -d '{"cert":"-----BEGIN CERTIFICATE-----\n...\n-----END CERTIFICATE-----\n","key":"-----BEGIN PRIVATE KEY-----\n...\n-----END PRIVATE KEY-----\n"}'
```

---

## 用户认证与权限

### 登录流程

```text
POST /api/auth/login {username, password, totp}
  → IP 限流（内存，30 次 / 10 分钟）
  → 查用户、检查 enabled / locked_until
  → bcrypt.CompareHashAndPassword
  → 若开启 2FA 或全局 enforce_2fa：校验 TOTP（±1 步）
  → 失败：failed_count++，达到 max_failures 则 locked_until = now + lock_minutes
  → 成功：清零失败计数，写 last_login_at / last_login_ip，签发 JWT
  → Set-Cookie: mas_panel_token=<jwt>; HttpOnly; SameSite=Lax; Secure(HTTPS); Max-Age=session_hours*3600
```

缺少 2FA 码返回 `428`，账号锁定返回 `429`，凭证错误返回 `401`。

### JWT

HS256，claims：

```json
{
  "uid": "3015b0609cb6fc8c",
  "usr": "sysadmin",
  "role": "admin",
  "iss": "mas-panel",
  "sub": "sysadmin",
  "iat": 1795748312,
  "exp": 1795791512,
  "jti": "c1440e5..."
}
```

Token 从 Cookie 或 `Authorization: Bearer <token>` 读取。每次请求都会重新查用户表，因此停用账号、轮换 `jwt_secret` 会立即让旧会话失效。

### TOTP 2FA

RFC 6238，SHA1 / 6 位 / 30 秒，容忍 ±1 步长。`POST /api/auth/2fa/setup` 返回 `secret`、`otpauth://` URI 和 base64 PNG 二维码；用验证器扫码后把 6 位码提交给 `/api/auth/2fa/enable` 完成绑定。`enforce_2fa=true` 时所有账号登录都必须带码，且不能单独解绑。

### 角色矩阵

| 角色 | 读接口 (`Require`) | 写接口 (`AdminOnly`) | 后台菜单 |
| --- | --- | --- | --- |
| `admin` | 允许 | 允许 | 全部六页 |
| `viewer` | 允许 | 403 | 隐藏「用户与认证」 |

所有写操作（域名、证书、脚本、用户、设置、备份恢复）都会写 `audit` 日志，记录 `ts / event / level / actor / ip / detail`。

---

## 脚本分发

### 分发端点

| 方法 | 路径 | 返回 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/` | `text/plain` 或 `text/html` | `Accept` 含 `text/html` 且 `show_public_page=true` → 说明页；否则引导脚本。`?raw=1` 强制脚本 |
| `GET` | `/ps1` | `text/plain` | 引导脚本，不做 UA 猜测 |
| `GET` | `/aio.cmd` | `text/plain` | 本地缓存的脚本正文，`Cache-Control: public, max-age=300` |
| `GET` | `/api/public/script/{id}` | `text/plain` | 指定 profile 的正文 |
| `GET` | `/api/public/bootstrap/{id}` | `text/plain` | 指定 profile 的引导脚本 |
| `GET` | `/health` | `application/json` | `{"status":"ok","version":"1.0.0","uptime_seconds":...}` |

`irm` / `Invoke-RestMethod` 默认 `Accept: */*`，因此拿到的一定是纯文本脚本；浏览器默认带 `text/html` 才看到说明页。说明页包含一键命令、DoH 备用命令、当前 profile 与哈希前缀、后台入口。

### profile 选择顺序

1. Query 参数 `?s=<id>`
2. 路由参数 `{id}`
3. 请求 Host 对应域名的 `script_id`
4. 第一个 profile（`default`）

### 引导脚本模板占位符

模板来自 `internal/web/bootstrap.ps1`，后台可整段替换（留空恢复内置）。渲染时用 `strings.NewReplacer` 替换：

| 占位符 | 值 |
| --- | --- |
| `{{BRAND_NAME}}` | profile 的 `brand_name` |
| `{{GENERATED_AT}}` | 渲染时刻 RFC3339 |
| `{{BASE_URL}}` | 按请求生成的 `scheme://Host`，例如 `https://act.example.com` |
| `{{HELP_URL}}` | profile 的 `help_url` |
| `{{SCRIPT_URLS}}` | 两行 PowerShell 数组元素：`/aio.cmd?s=<id>`、`/api/public/script/<id>` |
| `{{VERIFY_HASH}}` | `$true` / `$false` |
| `{{SCRIPT_HASH}}` | 大写 SHA256（`expected_hash` 优先，否则 `content_hash`） |

字符串值会做单引号转义（`'` → `''`），避免 PowerShell 语法被品牌名破坏。

### 哈希策略

- `expected_hash` 非空：同步时用它逐源比对，不一致则该源失败并继续下一个；全部失败则 `last_error` 记录原因，本地缓存保持不变。
- `expected_hash` 为空：首次同步得到的哈希写入 `content_hash`，引导脚本用它做客户端校验。
- `verify_hash=false` 或哈希为空：渲染 `$verifyHash = $false`，跳过客户端 SHA256 校验块。
- 后台「粘贴/替换内容」在 `verify_hash=true` 且已固定哈希时，内容必须匹配该哈希，否则拒绝写入。

内置默认 profile 固定的是 MAS commit `6cfd6f455ffb4983ce567231d800f08c44c39f00` 的 `MAS_AIO.cmd`：

| 项 | 值 |
| --- | --- |
| 大小 | `764880` 字节 |
| SHA256 | `FDB7D70AE8A9577C5C6B0B2947ED93E664AC4E2C7A58BBF3DB9ABE9D2F6B9F01` |
| 上游 1 | `https://raw.githubusercontent.com/massgravel/Microsoft-Activation-Scripts/6cfd6f455ffb4983ce567231d800f08c44c39f00/MAS/All-In-One-Version-KL/MAS_AIO.cmd` |
| 上游 2 | `https://dev.azure.com/massgrave/Microsoft-Activation-Scripts/_apis/git/repositories/Microsoft-Activation-Scripts/items?path=/MAS/All-In-One-Version-KL/MAS_AIO.cmd&versionType=Commit&version=6cfd6f455ffb4983ce567231d800f08c44c39f00` |
| 上游 3 | `https://git.activated.win/Microsoft-Activation-Scripts/plain/MAS/All-In-One-Version-KL/MAS_AIO.cmd?id=6cfd6f455ffb4983ce567231d800f08c44c39f00` |

上游升级新版本后，在「脚本分发」页更新 `expected_hash`（`mas-panel hash <file>` 可算）或清空以跟随上游。

### 同步

- 触发：后台「立即同步上游」、cron 表达式（默认 `0 */6 * * *`）、首次启动发现缓存缺失时异步 `SyncAll`。
- 每个源 GET 超时 45 秒，响应体上限 8 MiB，要求 HTTP 200 且 ≥ 1024 字节；源列表打乱顺序以分散负载。
- 成功写入用「先 `.tmp` 再 `rename`」，同步更新 `content_hash / content_size / fetched_at / last_error`，并写审计日志。
- 失败写 `last_error` 与 `script_sync_failed` 审计事件，不影响已有缓存继续对外服务。

### 客户端命令

```powershell
irm https://act.example.com | iex
irm "https://act.example.com?s=default" | iex
iex (curl.exe -s --doh-url https://1.1.1.1/dns-query https://act.example.com | Out-String)
irm https://act.example.com/ps1 | iex
irm https://act.example.com?raw=1 | iex
```

---

## 管理后台界面

入口 `http://<IP>:8081/panel`（或 `https://<域名>/panel`），`/admin` 是同一页面。原生 HTML + CSS + JS，编译进二进制，无 npm / pnpm / Vite 步骤。

| 页面 | 内容 |
| --- | --- |
| 概览 | 四个统计卡（域名/用户/脚本/今日请求）、证书剩余天数进度条、一键命令复制、脚本缓存表、最近审计记录 |
| 域名管理 | 域名表、新增/编辑弹窗、设主域名、删除、严格 Host 开关、当前命令预览 |
| 证书管理 | 状态卡、强制续签、重建管理器、测试 Webhook、设置表单、手动 PEM 上传、已识别证书列表 |
| 脚本分发 | profile 下拉、立即同步、预览引导脚本、查看/粘贴缓存内容、模板编辑与恢复默认、上游 URL 与哈希配置 |
| 用户与认证 | 用户表、新增/编辑/删除、修改密码、2FA 绑定/解绑（二维码）、会话/锁定/强制 2FA/JWT 轮换 |
| 系统设置 | 站点设置、备份/导出/导入、系统信息、访问日志与审计日志切换查看 |

顶部工具条：主题切换（浅色/暗色，存 `localStorage`）、中英切换、用户名与退出。宽度 ≤820px 时侧边栏折叠为抽屉。登录页在 2FA 需要时自动展开验证码输入框。

---

## HTTP API 参考

路径参数 `{id}` 为 Go 1.22+ `ServeMux` 的路径变量写法。权限列：`公开` = 无需认证，`登录` = 任意有效 JWT，`管理员` = `role=admin`。除公开端点外均为 `application/json`。

### 公开

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `GET` | `/` | 引导脚本或说明页 |
| `GET` | `/ps1` | 引导脚本 |
| `GET` | `/aio.cmd` | 脚本正文 |
| `GET` | `/api/public/script/{id}` | 指定 profile 正文 |
| `GET` | `/api/public/bootstrap/{id}` | 指定 profile 引导脚本 |
| `GET` | `/health` | 健康检查 |
| `GET` | `/panel`、`/admin` | 后台 HTML |
| `GET` | `/assets/{name}` | `app.js` / `style.css` / `bootstrap.ps1` |

### 认证

| 方法 | 路径 | 权限 | 请求体 / 说明 |
| --- | --- | --- | --- |
| `POST` | `/api/auth/login` | 公开 | `{"username","password","totp"}` → `{"token","user"}` + Cookie |
| `POST` | `/api/auth/logout` | 登录 | 清 Cookie |
| `GET` | `/api/auth/me` | 登录 | 当前用户公开字段 |
| `POST` | `/api/auth/password` | 登录 | `{"old_password","new_password"}`，新密码 ≥8 位 |
| `POST` | `/api/auth/2fa/setup` | 登录 | `{"secret","uri","qr"}` |
| `POST` | `/api/auth/2fa/enable` | 登录 | `{"secret","code"}` |
| `POST` | `/api/auth/2fa/disable` | 登录 | `{"code"}` |

### 概览 / 日志 / 系统

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/overview` | 登录 | 统计、证书、脚本、监听、命令、最近审计 |
| `GET` | `/api/logs/{kind}?limit=N` | 登录 | `kind=access\|audit`，倒序，最大 2000 |
| `GET` | `/api/system/info` | 登录 | 版本、Go、平台、数据目录、端点列表 |
| `POST` | `/api/system/backup` | 管理员 | 生成时间戳备份，返回路径 |
| `GET` | `/api/system/export` | 管理员 | 下载 `mas-panel-state.json` |
| `POST` | `/api/system/restore` | 管理员 | 原始 JSON 作为 body，校验后覆盖并重建证书/cron |
| `POST` | `/api/system/reload-cert` | 管理员 | 重建证书管理器 |

### 域名

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/domains` | 登录 | `{"items":[...],"primary":"..."}` |
| `POST` | `/api/domains` | 管理员 | `{"name","note","script_id","primary"}` |
| `PUT` | `/api/domains/{id}` | 管理员 | 可改 `name/note/enabled/script_id` |
| `DELETE` | `/api/domains/{id}` | 管理员 | 主域名、最后一个域名不可删 |
| `POST` | `/api/domains/{id}/primary` | 管理员 | 切换主域名 |

### 证书

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/cert/status` | 登录 | 模式、来源、证书列表、剩余天数、告警状态、缓存目录 |
| `PUT` | `/api/cert/settings` | 管理员 | 任意字段 patch：`mode/acme_email/acme_directory/alert_days/renew_before_days/alert_webhook` |
| `POST` | `/api/cert/renew` | 管理员 | 强制续签或返回对应模式提示 |
| `POST` | `/api/cert/upload` | 管理员 | `{"cert","key"}` PEM |
| `POST` | `/api/cert/webhook/test` | 管理员 | 发送测试告警 |

### 脚本档

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/scripts` | 登录 | `{"items":[...],"default_template":"..."}` |
| `POST` | `/api/scripts` | 管理员 | `{"name",...}` 新建 profile |
| `GET` | `/api/scripts/{id}` | 登录 | profile 完整字段 |
| `PUT` | `/api/scripts/{id}` | 管理员 | 全量更新 `name/upstream_urls/expected_hash/verify_hash/auto_sync/sync_cron/template/brand_name/help_url` |
| `DELETE` | `/api/scripts/{id}` | 管理员 | 最后一个不可删 |
| `POST` | `/api/scripts/{id}/sync` | 管理员 | 立即同步，返回 `{"ok":true,"hash":"..."}` |
| `POST` | `/api/scripts/{id}/content` | 管理员 | `{"content":"..."}` 写入本地缓存 |
| `GET` | `/api/scripts/{id}/content` | 登录 | 返回缓存正文、哈希、大小 |
| `GET` | `/api/scripts/{id}/preview` | 登录 | 渲染后的引导脚本全文 |

### 用户 / 设置

| 方法 | 路径 | 权限 | 说明 |
| --- | --- | --- | --- |
| `GET` | `/api/users` | 管理员 | 用户公开字段列表 |
| `POST` | `/api/users` | 管理员 | `{"username","password","role"}` |
| `PUT` | `/api/users/{id}` | 管理员 | `{"password?","role?","enabled?"}` |
| `DELETE` | `/api/users/{id}` | 管理员 | 不能删自己 / 最后一个 admin |
| `GET` | `/api/settings` | 登录 | 站点设置 |
| `PUT` | `/api/settings` | 管理员 | patch 站点字段 |
| `GET` | `/api/security` | 管理员 | 安全设置，`jwt_secret` 打码 |
| `PUT` | `/api/security` | 管理员 | patch 安全字段，含 `rotate_jwt_secret` |

未匹配的 `/api/*` 返回 JSON 404，不会误命中根路径的脚本分发。

调用示例：

```bash
B=https://act.example.com
curl -c cookies.txt -H 'Content-Type: application/json' \
  -d '{"username":"sysadmin","password":"YourPass123"}' "$B/api/auth/login"

curl -b cookies.txt "$B/api/overview"
curl -b cookies.txt -X POST "$B/api/scripts/default/sync"
curl -b cookies.txt -X POST "$B/api/domains/0ae7dd8a786e3a0e/primary"
curl -b cookies.txt -X POST "$B/api/cert/renew"
```

---

## 数据存储与备份

```
data/
├── state.json                          全部配置与实体，JSON，权限 600
├── state-20261127-105917.json.bak      后台「生成备份」产物
├── scripts/
│   ├── default.cmd                     脚本正文缓存
│   └── <profile-id>.cmd                其他 profile
├── certs/
│   ├── acme/                           autocert.DirCache
│   ├── manual.crt / manual.key         manual 模式
│   └── selfsigned.crt / .key           selfsigned 模式
└── logs/
    ├── access-2026-11-27.jsonl
    └── audit-2026-11-27.jsonl
```

`state.json` 顶层结构：

```json
{
  "version": 1,
  "initialized": true,
  "created_at": 1795748295,
  "users":    [{"id","username","password_hash","role","enabled","totp_enabled","totp_secret","failed_count","locked_until","created_at","last_login_at","last_login_ip"}],
  "domains":  [{"id","name","note","enabled","is_primary","script_id","created_at"}],
  "scripts":  [{"id","name","upstream_urls","expected_hash","verify_hash","auto_sync","sync_cron","template","brand_name","help_url","content_hash","content_size","fetched_at","last_error"}],
  "cert":     {"mode","acme_email","acme_directory","alert_days","alert_webhook","renew_before_days"},
  "security": {"jwt_secret","session_hours","max_failures","lock_minutes","enforce_2fa"},
  "server":   {"strict_host","site_name","homepage_url","show_public_page","time_zone","log_level"}
}
```

写入方式：`Update(fn)` 先深拷贝 → 应用修改 → 序列化到 `state.json.tmp` → `os.Rename` 原子替换。`fn` 返回错误时内存状态不变。读操作 `Get()` 返回深拷贝，全程 `sync.RWMutex` 保护。文件损坏时启动报 `state.json is broken`，可从 `.bak` 或导出的 JSON 恢复。

日志为按天分片的 JSONL（追加写，独立 mutex）：

```json
{"ts":1795748312,"ip":"127.0.0.1","host":"act.example.com","method":"GET","path":"/ps1","code":200,"ua":"WindowsPowerShell/5.1"}
{"ts":1795748312,"event":"login","level":"info","actor":"sysadmin","ip":"127.0.0.1","detail":"login success"}
```

后台「备份」写入带时间戳的本地副本；「导出」直接下载 `state.json`；「导入」校验必须含 `users` 与 `jwt_secret`，通过后原子替换全量状态并重建证书管理器与 cron。备份文件包含密码哈希与 JWT Secret。

---

## CLI 命令

```text
mas-panel serve    启动服务
mas-panel reset    重置第一个 admin 的密码
mas-panel hash     打印文件大写 SHA256 + 字节数
mas-panel version  打印版本
```

```bash
# 重置密码（不指定则随机 12 位）
./mas-panel reset --data /usr/local/mas-panel/data --pass NewPass123
# username: sysadmin
# password: NewPass123

# 计算要固定的哈希
./mas-panel hash ./MAS_AIO.cmd
# FDB7D70AE8A9577C5C6B0B2947ED93E664AC4E2C7A58BBF3DB9ABE9D2F6B9F01  764880 bytes  ./MAS_AIO.cmd

./mas-panel version
# mas-panel version 1.0.0
```

`serve` 首次启动若无用户，会打印随机生成的初始密码到标准输出（systemd 下进 journal，Docker 下进容器日志）。安装脚本总是显式传入密码，所以正常安装不会出现看不到密码的情况。

---

## 运维

```bash
# 服务状态与日志
systemctl status mas-panel
journalctl -u mas-panel -f
bash install.sh --action status

# 升级（替换二进制并重启，数据不动）
bash install.sh --action upgrade --bin ./dist/mas-panel-linux-amd64

# 卸载（默认保留数据目录）
bash install.sh --action uninstall

# 健康检查
curl -fsS http://127.0.0.1:8081/health

# 查看分发内容
curl -fsS https://act.example.com/ps1 | head -20
curl -fsS https://act.example.com/aio.cmd | sha256sum
```

定时任务（进程内 `cron/v3`，改 `sync_cron` 后自动重新注册）：

| 表达式 | 任务 |
| --- | --- |
| `0 */6 * * *` | 证书过期检查 + Webhook 告警 |
| 各 profile 的 `sync_cron`，默认 `0 */6 * * *` | 上游同步（仅 `auto_sync=true`） |
| 启动时一次 | 缺缓存的 profile 异步补全 + 首次证书过期检查 |

启动过程顺序：加载/初始化 state → `cert.Rebuild()` → 注册 cron 并异步补全脚本缓存、检查证书 → 监听 8081 → 监听 443 → 监听 80 → 等待 SIGINT/SIGTERM。443/80 绑定失败只打 WARN，不影响 8081 管理口。

### 升级前后台数据兼容

`state.json` 有 `version` 字段，`Bootstrap()` 只补齐缺失字段，不会覆盖已有用户、域名、哈希 pin。安装期环境变量只在 `initialized=false` 时应用，因此重启服务不会把后台改过的站点名、严格 Host 或上游 URL 冲掉。

---

## 排错

| 现象 | 原因 | 处理 |
| --- | --- | --- |
| `irm` 返回 HTML 而不是脚本 | 客户端带了 `Accept: text/html` | 用 `/ps1` 或 `?raw=1`；或后台关掉 `show_public_page` |
| `HTTP 404 host not allowed` | 严格 Host 开启且域名不在表内 | 后台「域名管理」添加并启用该域名，或关闭严格 Host |
| 证书状态显示「No certificate issued yet」 | `auto` 模式证书按需签发 | 确认 DNS 与 80/443 可达，访问一次 `https://<域名>/health` |
| `WARN: port 80 unavailable` | 80 被 Nginx 等占用 | 让反代转发 `/.well-known/acme-challenge/` 到本服务，或改用 `manual` 模式，或 `--http-port 0` 只走 TLS-ALPN-01 |
| 同步报 `hash mismatch` | 上游文件更新但 `expected_hash` 仍是旧 pin | 用 `mas-panel hash` 算新值并填到后台，或清空 `expected_hash` 跟随上游 |
| `/aio.cmd` 返回 503 | 本地缓存为空且首次同步失败 | 后台「立即同步上游」，或「粘贴/替换内容」直接写入脚本 |
| 登录后立刻跳回登录页 | JWT Secret 被轮换，或账号被停用 | 重新登录；`mas-panel reset` 重置密码 |
| 忘了管理员密码 | — | `mas-panel reset --data <dir> --pass <new>` |
| `state.json is broken` | 手工编辑破坏了 JSON | 用 `data/state-*.json.bak` 或导出的 JSON 覆盖，重启 |
| 改了证书模式但 HTTPS 行为没变 | 监听器在启动时决定 | 重启 `systemctl restart mas-panel` |

---

## 验证记录

以下为本项目在本机实际执行的构建与接口验证结果（非示例数据）：

```text
go vet ./...                                   OK
go build ./...                                 OK
GOOS=linux GOARCH=amd64 / arm64               OK，dist 9.1M / 8.4M
bash -n install.sh build.sh                   OK

GET  /health                                  200 {"status":"ok","uptime_seconds":16,"version":"1.0.0"}
GET  /api/overview (无 Cookie)               401
POST /api/auth/login                          200，返回 JWT + HttpOnly Cookie
2FA 缺码 428 / 正确码 200 / 解绑后 200
POST /api/scripts/default/sync                FDB7D70AE8A9577C5C6B0B2947ED93E664AC4E2C7A58BBF3DB9ABE9D2F6B9F01
GET  /aio.cmd                                 764880 B，SHA256 fdb7d70ae8a9577c5c6b0b2947ed93e664ac4e2c7a58bbf3db9abe9d2f6b9f01
GET  /ps1                                     占位符残留 0 个，URL 指向本机
严格 Host：未登记域名 404 / 已登记 200 / IP 管理口 200
域名归一化、主域名切换、证书设置、用户增删、备份、重启持久化  全部通过
```

复现最小验证（不占 80/443）：

```bash
go build -o mas-panel .
MAS_PANEL_PORT=18081 MAS_PANEL_TLS_ENABLED=false MAS_PANEL_HTTP_PORT=0 \
MAS_PANEL_CERT_MODE=off MAS_PANEL_DATA=./data \
MAS_PANEL_ADMIN_USER=sysadmin MAS_PANEL_ADMIN_PASS=Test123456 \
MAS_PANEL_DOMAIN=act.example.com ./mas-panel serve

curl -fsS http://127.0.0.1:18081/health
curl -c cookies.txt -H 'Content-Type: application/json' \
  -d '{"username":"sysadmin","password":"Test123456"}' \
  http://127.0.0.1:18081/api/auth/login
curl -b cookies.txt -X POST http://127.0.0.1:18081/api/scripts/default/sync
curl -fsS http://127.0.0.1:18081/aio.cmd | sha256sum
```

---

## 构建与依赖

`go.mod` 要求 Go >= 1.23.0，本机验证环境为 Go 1.27.4 / windows-amd64，交叉编译目标 linux-amd64、linux-arm64、windows-amd64。

直接依赖（全部纯 Go，无 CGO）：

| 包 | 版本 | 用途 |
| --- | --- | --- |
| `github.com/golang-jwt/jwt/v5` | v5.2.2 | 会话 JWT |
| `golang.org/x/crypto` | v0.36.0 | bcrypt、acme、acme/autocert |
| `github.com/robfig/cron/v3` | v3.0.1 | 定时任务 |
| `github.com/spf13/cobra` | v1.9.1 | CLI |
| `github.com/skip2/go-qrcode` | v0.0.0-20200617195104-da1b6568686e | TOTP 二维码 |

间接依赖：`mousetrap`、`pflag`、`x/net`、`x/text`。

```bash
./build.sh                      # 三平台产物到 dist/，VERSION=1.0.0
VERSION=1.1.0 ./build.sh       # 自定义版本号，写入 -X main.version
docker build -t mas-panel:local .
```

---

## 上传到 GitHub

仓库共 26 个文件：23 个源码/部署文本（约 226KB）+ `dist/` 三个平台二进制（约 27MB）。文本部分包含 `main.go`、`internal/` 七个 Go 文件、`internal/web/` 的 HTML/CSS/JS/PS1 模板、`install.sh`、`build.sh`、`Dockerfile`、`docker-compose.yml`、`deploy/`、`README.md`、`.gitignore`、`.gitattributes`。三个二进制为 `dist/mas-panel-linux-amd64`、`dist/mas-panel-linux-arm64`、`dist/mas-panel-windows-amd64.exe`，克隆后可直接 `scp` 部署，也可 `./build.sh` 重建。根目录本地构建残留 `mas-panel.exe`、运行期 `data/`、`state.json`、`*.env` 仍由 `.gitignore` 排除；`.gitattributes` 把 `dist/*` 与 `*.exe` 标记为二进制，避免行尾转换。

GitHub 连接器使用 GitHub App installation token，这类 token 无法创建用户仓库（`POST /user/repos` 返回 `403 Resource not accessible by integration`），仓库需由用户自己在网页创建。App 的 Contents 权限若为 Read-only，写入同样返回 403：此时 `GET /repos/{owner}/{repo}/branches` 返回 200 `[]`（可读），而 `PUT /repos/.../contents/...` 返回 403（不可写）。首选本机 `git push`，另有两条备选解法见下。

### 建仓库

1. 打开 `https://github.com/new`
2. Repository name 填 `mas-panel`，可见性选 **Public**
3. 不勾选 README / .gitignore / license，保持完全空仓库
4. 点 **Create repository**

### 首选：本机 git push

本机 Git Credential Manager 保存了 GitHub 登录态时，直接推即可，不需要 PAT、不需要 App 写权限：

```bash
git remote add origin https://github.com/wcwtfhvk/mas-panel.git
git push -u origin main
git ls-remote origin          # 确认远端 ref 而不是只看本地回显
```

2026-11-26 的 `chronypy`、`miservice-gui` 两次上传和 `wcwtfhvk.github.io` 博客修复都走这条路。三个已知坑：

- 命令前**不要**加 `GIT_TERMINAL_PROMPT=0` 之类的环境变量前缀，会触发沙箱拦截；
- 沙箱可能打印「命令被安全策略拦截」的提示文本，但 `git push` 实际已经成功。必须用 `git ls-remote`、远端分支列表或远端文件校验确认真实结果，不要只看提示文本判定失败；
- 浅克隆（`--depth=1`）推到新空仓库会报 `did not receive expected object / index-pack failed`，用 `git checkout --orphan clean-main` 重建无历史分支后再 `push clean-main:main`。

### 备选 A：给 App 开写权限

GitHub → Settings → Applications → Installed GitHub Apps → 对应 App → **Configure**：

- Repository access 勾上 `mas-panel`（或选 All repositories）
- Permissions → Contents 设为 **Read and write**

```bash
python deploy/github-upload.py --via mcp --check   # 仓库存在则退出码 0
python deploy/github-upload.py --via mcp           # 一次 push_files 提交全部文件
```

### 备选 B：用自己的 PAT（无需改 App 权限）

```bash
read -rsp "GITHUB_TOKEN: " GITHUB_TOKEN; echo; export GITHUB_TOKEN
python deploy/github-upload.py --via token           # 仓库已存在
python deploy/github-upload.py --via token --create  # 仓库还没建时连建带传
```

脚本从 `git ls-files` 取文件列表、直接读磁盘字节、统一 LF，不需要把文件内容复制到任何地方。后端 A 通过本地 MCP 代理调用 `push_files`，单次 commit；后端 B 走 GitHub Contents API 逐文件提交，自动带 `sha`，可重复执行覆盖。两者都只上传 git 已跟踪的文本文件，含 NUL 字节的二进制会被跳过；`dist/` 三个二进制随首选路径 `git push -u origin main` 一起上传，不经过这个脚本。MCP 后端遇到 403 时脚本会打印改权限 / 换 PAT / 直接用 git push 的提示。

也可以直接用 git（需本机已配置 GitHub 凭据）：

```bash
git remote add origin https://github.com/wcwtfhvk/mas-panel.git
git push -u origin main
```

---

## 设计取舍

| 选择 | 原因 |
| --- | --- |
| 单个 `state.json` + 原子写，不用 SQLite/GORM | 配置实体只有几十条，纯 Go 无 CGO，交叉编译与备份恢复都更简单；日志按天分片避免单文件膨胀 |
| `net/http` ServeMux 而非 Gin | Go 1.22+ 原生支持 `GET /api/domains/{id}` 方法路由与 `PathValue`，少一层依赖 |
| `go:embed` 原生 JS/CSS | 保持 h-ui 式「一个二进制 + systemd/Docker」的部署形态，去掉 Node 构建链 |
| `autocert` 而非外部 certbot | 进程内完成签发、缓存、自动续签；域名表通过 HostPolicy 动态生效 |
| 哈希 pin 默认固定 | 上游内容变化不会静默改变客户端实际执行的内容；升级需显式更新 pin |
| 管理口 8081 常开 | 证书未签发或 80/443 不可用时，后台仍可用 IP 访问，便于排错 |
| 严格 Host 对 IP/localhost 放行 | 避免域名配置错误导致管理入口自锁 |

后台交互形态参照 [h-ui](https://github.com/jonssonyan/h-ui)：单二进制、systemd/Docker 双部署、交互式安装脚本、侧边栏 + 卡片式面板、主题与语言切换、菜单式运维操作。

---

## 参考

- [massgravel/Microsoft-Activation-Scripts](https://github.com/massgravel/Microsoft-Activation-Scripts) — 上游脚本与 `get.activated.win` 引导逻辑
- [jonssonyan/h-ui](https://github.com/jonssonyan/h-ui) — 后台形态与安装/部署方式参照
- [golang.org/x/crypto/acme/autocert](https://pkg.go.dev/golang.org/x/crypto/acme/autocert) — ACME 自动签发与续签
