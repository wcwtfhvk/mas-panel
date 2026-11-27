#!/usr/bin/env bash
# MAS Panel installer - interactive customization first, then install.
# Non-interactive:  MAS_PANEL_DOMAIN=act.example.com MAS_PANEL_ADMIN_PASS=xxx bash install.sh --yes --action install
PATH=/bin:/sbin:/usr/bin:/usr/sbin:/usr/local/bin:/usr/local/sbin:~/bin
export PATH

NONINTERACTIVE=0
BIN_ARG=""
ACTION=""
SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"

init_var() {
  INSTALL_DIR=/usr/local/mas-panel
  CONF_DIR=/etc/mas-panel
  ENV_FILE=/etc/mas-panel/mas-panel.env
  SERVICE_FILE=/etc/systemd/system/mas-panel.service
  DOCKER_DIR=/opt/mas-panel

  ARCH="$(uname -m)"
  case "$ARCH" in
    x86_64|amd64) ARCH=amd64 ;;
    aarch64|arm64) ARCH=arm64 ;;
    *) ARCH=amd64 ;;
  esac

  MP_LISTEN="${MAS_PANEL_LISTEN:-0.0.0.0}"
  MP_PORT="${MAS_PANEL_PORT:-8081}"
  MP_HTTP_PORT="${MAS_PANEL_HTTP_PORT:-80}"
  MP_TLS_PORT="${MAS_PANEL_TLS_PORT:-443}"
  MP_TLS_ENABLED="${MAS_PANEL_TLS_ENABLED:-true}"
  MP_DOMAIN="${MAS_PANEL_DOMAIN:-localhost}"
  MP_ADMIN_USER="${MAS_PANEL_ADMIN_USER:-sysadmin}"
  MP_ADMIN_PASS="${MAS_PANEL_ADMIN_PASS:-}"
  MP_CERT_MODE="${MAS_PANEL_CERT_MODE:-auto}"
  MP_ACME_EMAIL="${MAS_PANEL_ACME_EMAIL:-}"
  MP_TZ="${MAS_PANEL_TZ:-Asia/Shanghai}"
  MP_DATA="${MAS_PANEL_DATA:-$INSTALL_DIR/data}"
  MP_STRICT_HOST="${MAS_PANEL_STRICT_HOST:-true}"
  MP_PUBLIC_PAGE="${MAS_PANEL_PUBLIC_PAGE:-true}"
  MP_SITE_NAME="${MAS_PANEL_SITE_NAME:-MAS Panel}"
  MP_LOG_LEVEL="${MAS_PANEL_LOG_LEVEL:-info}"
  MP_BIN_URL="${MAS_PANEL_BIN_URL:-}"
  MP_UPSTREAMS="${MAS_PANEL_UPSTREAMS:-}"
  LANG_SEL="${MAS_PANEL_LANG:-zh}"
  BIN=""
}

echo_content() {
  case "$1" in
    red) echo -e "\033[31m$2\033[0m" ;;
    green) echo -e "\033[32m$2\033[0m" ;;
    yellow) echo -e "\033[33m$2\033[0m" ;;
    blue) echo -e "\033[34m$2\033[0m" ;;
    sky) echo -e "\033[36m$2\033[0m" ;;
    *) echo -e "$2" ;;
  esac
}
msg() { if [ "$LANG_SEL" = "en" ]; then echo "$2"; else echo "$1"; fi; }

random_str() {
  if command -v openssl >/dev/null 2>&1; then
    openssl rand -hex 6
  else
    head -c 24 /dev/urandom | base64 | tr -dc 'A-Za-z0-9' | head -c 12
  fi
}

check_sys() {
  if [ "$(id -u)" != "0" ]; then
    echo_content red "$(msg '必须使用 root 运行此脚本' 'You must be root to run this script')"
    exit 1
  fi
  if ! command -v systemctl >/dev/null 2>&1 && [ "$ACTION" != "docker" ]; then
    echo_content yellow "$(msg '未检测到 systemd，Docker 安装方式请使用 --action docker' 'systemd not found; use --action docker')"
  fi
}

select_language() {
  [ "$NONINTERACTIVE" = "1" ] && return
  echo_content sky "1. 简体中文 (默认)   2. English"
  read -r -p "$(msg '请选择语言' 'Select language'): " l
  [ "$l" = "2" ] && LANG_SEL=en || LANG_SEL=zh
}

ask() {
  local prompt="$1" def="$2" var="$3" input
  if [ "$NONINTERACTIVE" = "1" ]; then return; fi
  read -r -p "$prompt [$def]: " input
  if [ -z "$input" ]; then printf -v "$var" '%s' "$def"; else printf -v "$var" '%s' "$input"; fi
}

ask_bool() {
  local prompt="$1" def="$2" var="$3" input
  if [ "$NONINTERACTIVE" = "1" ]; then return; fi
  read -r -p "$prompt [y/n, $def]: " input
  case "$input" in
    y|Y|yes) printf -v "$var" '%s' "true" ;;
    n|N|no) printf -v "$var" '%s' "false" ;;
    *) printf -v "$var" '%s' "$def" ;;
  esac
}

customize() {
  echo_content green "===== $(msg '安装前自定义配置' 'Customize before install') ====="
  ask "$(msg '主域名（已解析到本机）' 'Primary domain (points to this server)')" "$MP_DOMAIN" MP_DOMAIN
  ask "$(msg '站点名称' 'Site name')" "$MP_SITE_NAME" MP_SITE_NAME
  ask "$(msg '管理面板 HTTP 端口' 'Panel HTTP port')" "$MP_PORT" MP_PORT
  ask "$(msg 'HTTPS 端口' 'HTTPS port')" "$MP_TLS_PORT" MP_TLS_PORT
  ask "$(msg 'ACME HTTP-01 端口 (0=禁用)' 'ACME HTTP-01 port (0=disable)')" "$MP_HTTP_PORT" MP_HTTP_PORT
  ask "$(msg '证书模式 auto/manual/selfsigned/off' 'Cert mode auto/manual/selfsigned/off')" "$MP_CERT_MODE" MP_CERT_MODE
  ask_bool "$(msg '启用 HTTPS 监听' 'Enable HTTPS listener')" "$MP_TLS_ENABLED" MP_TLS_ENABLED
  if [ "$MP_CERT_MODE" = "auto" ]; then
    ask "$(msg 'ACME 通知邮箱（可空）' 'ACME account email (optional)')" "${MP_ACME_EMAIL:-none}" MP_ACME_EMAIL
    [ "$MP_ACME_EMAIL" = "none" ] && MP_ACME_EMAIL=""
  fi
  ask "$(msg '管理员用户名' 'Admin username')" "$MP_ADMIN_USER" MP_ADMIN_USER
  ask "$(msg '管理员密码（回车=随机生成）' 'Admin password (empty=random)')" "" MP_ADMIN_PASS
  [ -z "$MP_ADMIN_PASS" ] && MP_ADMIN_PASS="$(random_str)"
  ask "$(msg '数据目录' 'Data directory')" "$MP_DATA" MP_DATA
  ask "$(msg '时区' 'Time zone')" "$MP_TZ" MP_TZ
  ask_bool "$(msg '严格 Host 校验' 'Strict Host check')" "$MP_STRICT_HOST" MP_STRICT_HOST
  ask_bool "$(msg '浏览器访问根路径显示说明页' 'Show public landing page in browsers')" "$MP_PUBLIC_PAGE" MP_PUBLIC_PAGE
  ask "$(msg '自定义上游 URL（多个用 | 分隔，回车=使用内置官方源）' 'Custom upstream URLs (separated by |, empty=built-in)')" "" MP_UPSTREAMS
  echo_content green "===== $(msg '配置确认' 'Configuration summary') ====="
  echo_content sky "$(msg '主域名' 'Domain')      : $MP_DOMAIN"
  echo_content sky "Panel          : http://$MP_LISTEN:$MP_PORT/panel"
  echo_content sky "HTTPS          : $MP_TLS_ENABLED : $MP_TLS_PORT  cert=$MP_CERT_MODE  acme-http=$MP_HTTP_PORT"
  echo_content sky "Admin          : $MP_ADMIN_USER / $MP_ADMIN_PASS"
  echo_content sky "Data           : $MP_DATA   TZ=$MP_TZ"
  echo_content sky "StrictHost     : $MP_STRICT_HOST   PublicPage=$MP_PUBLIC_PAGE"
  echo_content sky "Command        : irm https://$MP_DOMAIN | iex"
  if [ "$NONINTERACTIVE" != "1" ]; then
    read -r -p "$(msg '确认安装？' 'Proceed?') [Y/n]: " ok
    case "$ok" in n|N|no) echo_content yellow "$(msg '已取消' 'Cancelled')"; exit 0 ;; esac
  fi
}

locate_binary() {
  if [ -n "$BIN_ARG" ] && [ -f "$BIN_ARG" ]; then BIN="$BIN_ARG"; return 0; fi
  local c
  for c in "$SCRIPT_DIR/mas-panel-linux-$ARCH" "$SCRIPT_DIR/dist/mas-panel-linux-$ARCH" \
           "$SCRIPT_DIR/mas-panel" "$PWD/mas-panel-linux-$ARCH" "$PWD/dist/mas-panel-linux-$ARCH"; do
    if [ -f "$c" ]; then BIN="$c"; return 0; fi
  done
  if [ -n "$MP_BIN_URL" ]; then
    echo_content yellow "$(msg '从 MAS_PANEL_BIN_URL 下载二进制' 'Downloading binary from MAS_PANEL_BIN_URL')"
    if curl -fsSL "$MP_BIN_URL" -o /tmp/mas-panel-bin; then BIN=/tmp/mas-panel-bin; return 0; fi
  fi
  echo_content red "$(msg '未找到 Linux 二进制。先执行 ./build.sh 生成 dist/mas-panel-linux-'"$ARCH"', 或用 --bin 指定。' 'Linux binary not found. Run ./build.sh or use --bin <path>.')"
  return 1
}

write_env() {
  mkdir -p "$CONF_DIR" "$MP_DATA"
  cat > "$ENV_FILE" <<EOF
MAS_PANEL_LISTEN=$MP_LISTEN
MAS_PANEL_PORT=$MP_PORT
MAS_PANEL_HTTP_PORT=$MP_HTTP_PORT
MAS_PANEL_TLS_PORT=$MP_TLS_PORT
MAS_PANEL_TLS_ENABLED=$MP_TLS_ENABLED
MAS_PANEL_DATA=$MP_DATA
MAS_PANEL_DOMAIN=$MP_DOMAIN
MAS_PANEL_ADMIN_USER=$MP_ADMIN_USER
MAS_PANEL_ADMIN_PASS="$MP_ADMIN_PASS"
MAS_PANEL_CERT_MODE=$MP_CERT_MODE
MAS_PANEL_ACME_EMAIL="$MP_ACME_EMAIL"
MAS_PANEL_TZ=$MP_TZ
MAS_PANEL_STRICT_HOST=$MP_STRICT_HOST
MAS_PANEL_PUBLIC_PAGE=$MP_PUBLIC_PAGE
MAS_PANEL_SITE_NAME="$MP_SITE_NAME"
MAS_PANEL_LOG_LEVEL=$MP_LOG_LEVEL
MAS_PANEL_UPSTREAMS="$MP_UPSTREAMS"
TZ=$MP_TZ
EOF
  chmod 600 "$ENV_FILE"
}

write_service() {
  if [ -f "$SCRIPT_DIR/deploy/mas-panel.service" ]; then
    cp -f "$SCRIPT_DIR/deploy/mas-panel.service" "$SERVICE_FILE"
  elif [ -f "$SCRIPT_DIR/mas-panel.service" ]; then
    cp -f "$SCRIPT_DIR/mas-panel.service" "$SERVICE_FILE"
  else
    cat > "$SERVICE_FILE" <<'EOF'
[Unit]
Description=MAS Panel - self-hosted script distributor and management panel
After=network-online.target
Wants=network-online.target
[Service]
Type=simple
User=root
EnvironmentFile=/etc/mas-panel/mas-panel.env
WorkingDirectory=/usr/local/mas-panel
ExecStart=/usr/local/mas-panel/mas-panel serve
Restart=always
RestartSec=3
LimitNOFILE=65535
[Install]
WantedBy=multi-user.target
EOF
  fi
}

wait_ready() {
  local i
  for i in $(seq 1 20); do
    if curl -fsS "http://127.0.0.1:$MP_PORT/health" >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  return 1
}

print_result() {
  echo_content green "=================================================="
  echo_content yellow "  Panel   : http://<server-ip>:$MP_PORT/panel"
  echo_content yellow "  Site    : https://$MP_DOMAIN"
  echo_content yellow "  Command : irm https://$MP_DOMAIN | iex"
  echo_content yellow "  Admin   : $MP_ADMIN_USER / $MP_ADMIN_PASS"
  echo_content yellow "  Config  : $ENV_FILE"
  echo_content yellow "  Data    : $MP_DATA"
  echo_content sky   "  journalctl -u mas-panel -f"
  echo_content green "=================================================="
}

install_systemd() {
  if systemctl list-units --type=service --all 2>/dev/null | grep -q 'mas-panel.service'; then
    echo_content yellow "$(msg '已安装，请使用 upgrade' 'Already installed; use upgrade')"
    return 0
  fi
  locate_binary || return 1
  mkdir -p "$INSTALL_DIR" "$MP_DATA"
  cp -f "$BIN" "$INSTALL_DIR/mas-panel" && chmod 755 "$INSTALL_DIR/mas-panel"
  write_env
  write_service
  timedatectl set-timezone "$MP_TZ" >/dev/null 2>&1 || true
  systemctl daemon-reload
  systemctl enable mas-panel >/dev/null 2>&1
  systemctl restart mas-panel
  if wait_ready; then
    echo_content green "$(msg '服务启动成功' 'Service is up')"
  else
    echo_content red "$(msg '服务未就绪，检查 journalctl -u mas-panel' 'Service not ready, check journalctl -u mas-panel')"
  fi
  print_result
  if [ "$MP_CERT_MODE" = "auto" ] && [ "$MP_DOMAIN" != "localhost" ]; then
    echo_content sky "$(msg '触发首次 ACME 签发（需 80/443 可达且 DNS 已生效）…' 'Triggering first ACME issuance (needs 80/443 + DNS)…')"
    curl -k -fsS --max-time 25 "https://$MP_DOMAIN/health" >/dev/null 2>&1 \
      && echo_content green "$(msg '证书签发已触发' 'Certificate request triggered')" \
      || echo_content yellow "$(msg '暂未签发：确认 DNS 与防火墙后，访问一次 https://域名 即可' 'Not issued yet: fix DNS/firewall then visit https://domain once')"
  fi
}

install_docker() {
  if ! command -v docker >/dev/null 2>&1; then
    echo_content red "$(msg '未安装 Docker' 'Docker not found')"; return 1
  fi
  if [ ! -f "$SCRIPT_DIR/Dockerfile" ] || [ ! -f "$SCRIPT_DIR/docker-compose.yml" ]; then
    echo_content red "$(msg '请把 Dockerfile 与 docker-compose.yml 放在 install.sh 同目录' 'Put Dockerfile and docker-compose.yml next to install.sh')"
    return 1
  fi
  mkdir -p "$DOCKER_DIR/data"
  cat > "$DOCKER_DIR/.env" <<EOF
TZ=$MP_TZ
MAS_PANEL_PORT=$MP_PORT
MAS_PANEL_HTTP_PORT=$MP_HTTP_PORT
MAS_PANEL_TLS_PORT=$MP_TLS_PORT
MAS_PANEL_TLS_ENABLED=$MP_TLS_ENABLED
MAS_PANEL_DOMAIN=$MP_DOMAIN
MAS_PANEL_ADMIN_USER=$MP_ADMIN_USER
MAS_PANEL_ADMIN_PASS=$MP_ADMIN_PASS
MAS_PANEL_CERT_MODE=$MP_CERT_MODE
MAS_PANEL_ACME_EMAIL=$MP_ACME_EMAIL
MAS_PANEL_STRICT_HOST=$MP_STRICT_HOST
MAS_PANEL_PUBLIC_PAGE=$MP_PUBLIC_PAGE
MAS_PANEL_SITE_NAME=$MP_SITE_NAME
EOF
  chmod 600 "$DOCKER_DIR/.env"
  if docker compose version >/dev/null 2>&1; then
    docker compose --env-file "$DOCKER_DIR/.env" -f "$SCRIPT_DIR/docker-compose.yml" up -d --build
  else
    docker-compose --env-file "$DOCKER_DIR/.env" -f "$SCRIPT_DIR/docker-compose.yml" up -d --build
  fi
  print_result
}

upgrade() {
  locate_binary || return 1
  cp -f "$BIN" "$INSTALL_DIR/mas-panel" && chmod 755 "$INSTALL_DIR/mas-panel"
  if [ -f "$SERVICE_FILE" ]; then
    write_service
    systemctl daemon-reload
    systemctl restart mas-panel
    wait_ready && echo_content green "$(msg '升级完成' 'Upgrade complete')" || echo_content red "$(msg '升级后服务未就绪' 'Service not ready after upgrade')"
  else
    echo_content yellow "$(msg 'systemd 未安装，二进制已更新' 'Binary updated; systemd unit not found')"
  fi
}

uninstall() {
  systemctl stop mas-panel >/dev/null 2>&1 || true
  systemctl disable mas-panel >/dev/null 2>&1 || true
  rm -f "$SERVICE_FILE"
  systemctl daemon-reload
  rm -rf "$INSTALL_DIR"
  echo_content green "$(msg '已卸载（数据目录默认保留）' 'Uninstalled (data kept)')"
  if [ "$NONINTERACTIVE" != "1" ]; then
    read -r -p "$(msg '同时删除数据与配置？' 'Also delete data and config?') [y/N]: " d
    case "$d" in y|Y) rm -rf "$MP_DATA" "$CONF_DIR"; echo_content green "$(msg '已删除' 'Deleted')" ;; esac
  fi
}

reset_pass() {
  if [ ! -x "$INSTALL_DIR/mas-panel" ]; then
    echo_content red "$(msg '未找到已安装二进制' 'Installed binary not found')"; return 1
  fi
  "$INSTALL_DIR/mas-panel" reset --data "$MP_DATA"
}

show_status() {
  systemctl status mas-panel --no-pager 2>/dev/null | head -12 || true
  echo_content sky "--- health ---"
  curl -fsS "http://127.0.0.1:$MP_PORT/health" || true
  echo
}

show_menu() {
  clear
  echo_content green '
        __  __    _    ____    ____   _    _   _ ___ 
       |  \/  |  / \  / ___|  |  _ \ / \  | \ | |_ _|
       | |\/| | / _ \ \___ \  | |_) / _ \ |  \| || | 
       | |  | |/ ___ \ ___) | |  __/ ___ \| |\  || | 
       |_|  |_/_/   \_\____/  |_| /_/   \_\_| \_|___|
'
  echo_content blue "=============================================================="
  echo_content sky  "$(msg '自托管脚本分发 + 管理后台' 'Self-hosted script distributor + panel')"
  echo_content blue "=============================================================="
  echo_content yellow "1. $(msg '安装 (systemd，推荐)' 'Install (systemd, recommended)')"
  echo_content yellow "2. $(msg '安装 (Docker)' 'Install (Docker)')"
  echo_content yellow "3. $(msg '升级' 'Upgrade')"
  echo_content yellow "4. $(msg '卸载' 'Uninstall')"
  echo_content red   "=============================================================="
  echo_content yellow "5. $(msg '重置管理员密码' 'Reset admin password')"
  echo_content yellow "6. $(msg '查看状态' 'Show status')"
  echo_content yellow "0. $(msg '退出' 'Exit')"
  echo_content blue "=============================================================="
  read -r -p "$(msg '请选择' 'Choose'): " opt
  case "$opt" in
    1) ACTION=install ;;
    2) ACTION=docker ;;
    3) ACTION=upgrade ;;
    4) ACTION=uninstall ;;
    5) ACTION=reset ;;
    6) ACTION=status ;;
    *) exit 0 ;;
  esac
}

main() {
  while [ $# -gt 0 ]; do
    case "$1" in
      -y|--yes) NONINTERACTIVE=1 ;;
      --bin) shift; BIN_ARG="$1" ;;
      --action) shift; ACTION="$1" ;;
      install|docker|upgrade|uninstall|reset|status) ACTION="$1" ;;
      *) echo_content yellow "unknown arg: $1" ;;
    esac
    shift
  done
  init_var
  check_sys
  select_language
  if [ -z "$ACTION" ]; then
    if [ "$NONINTERACTIVE" = "1" ]; then
      ACTION="${MAS_PANEL_ACTION:-install}"
    else
      ACTION="${MAS_PANEL_ACTION:-}"
      [ -z "$ACTION" ] && show_menu
    fi
  fi
  case "$ACTION" in
    install) customize; install_systemd ;;
    docker) customize; install_docker ;;
    upgrade) upgrade ;;
    uninstall) uninstall ;;
    reset) reset_pass ;;
    status) show_status ;;
    *) echo_content red "unknown action: $ACTION"; exit 1 ;;
  esac
}

main "$@"
