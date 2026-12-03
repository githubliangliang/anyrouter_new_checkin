#!/usr/bin/env bash
set -euo pipefail

module_dir=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
config_file="$module_dir/deploy/release-vps.local.sh"

if (( $# != 0 )); then
  printf '%s\n' '请在 deploy/release-vps.local.sh 中填写 VPS 发布配置，然后直接运行脚本。' >&2
  exit 2
fi

destination=
binary=
if [[ -f $config_file ]]; then
  source "$config_file"
fi

if [[ ! $destination =~ ^[a-zA-Z0-9_][a-zA-Z0-9_.@-]*$ || $binary != /* ]]; then
  printf '%s\n' '请在 deploy/release-vps.local.sh 中填写有效的 SSH 目标和远端二进制绝对路径。' >&2
  exit 2
fi

ssh_options=(-o BatchMode=yes -o StrictHostKeyChecking=yes -o ConnectTimeout=8)
run_ssh() {
  ssh "${ssh_options[@]}" -- "$destination" "$@"
}

build_dir=$(mktemp -d)
remote_dir=
cleanup() {
  rm -rf -- "$build_dir"
  if [[ -n $remote_dir ]]; then
    run_ssh "rm -rf -- $remote_dir" >/dev/null 2>&1 || true
  fi
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

machine=$(run_ssh 'uname -m')
case "$machine" in
  x86_64) goarch=amd64 ;;
  aarch64|arm64) goarch=arm64 ;;
  *) printf '暂不支持的 VPS 架构 %s\n' "$machine" >&2; exit 1 ;;
esac
printf '构建 linux/%s 二进制\n' "$goarch"
(
  cd -- "$module_dir"
  CGO_ENABLED=0 GOOS=linux GOARCH=$goarch go build -trimpath -o "$build_dir/new_checkin" .
)
checksum=$(sha256sum < "$build_dir/new_checkin")
checksum=${checksum%% *}
stage=$(run_ssh 'mktemp -d /tmp/new-checkin-release.XXXXXXXXXX')
if [[ ! $stage =~ ^/tmp/new-checkin-release\.[A-Za-z0-9]+$ ]]; then
  printf '%s\n' 'VPS 临时目录无法确认。' >&2
  exit 1
fi
remote_dir=$stage
scp -q "${ssh_options[@]}" -- "$build_dir/new_checkin" "$destination:$remote_dir/new_checkin"

{
  printf 'binary=%q\nstage=%q\nchecksum=%q\n' "$binary" "$remote_dir" "$checksum"
  cat <<'REMOTE'
set -euo pipefail
umask 077
service=new-checkin.service
backup_root=/var/backups/new-checkin

if [[ ! -f $binary || ! -x $binary || -L $binary ]]; then
  printf '找不到可替换的 VPS 二进制 %s\n' "$binary" >&2
  exit 1
fi
if [[ $(systemctl show -p LoadState --value "$service") != loaded ]]; then
  printf '找不到已安装的服务 %s\n' "$service" >&2
  exit 1
fi
if [[ -L $backup_root ]]; then
  printf '备份目录不能是符号链接 %s\n' "$backup_root" >&2
  exit 1
fi
install -d -o root -g root -m 0700 -- "$backup_root"
exec 9<"$backup_root"
if ! flock -n 9; then
  printf '%s\n' '已有发布正在进行。' >&2
  exit 1
fi

was_running=0
pid=$(systemctl show -p MainPID --value "$service")
if [[ $pid =~ ^[1-9][0-9]*$ ]]; then
  if [[ ! $binary -ef /proc/$pid/exe ]]; then
    printf '正在运行的服务与目标二进制路径不匹配 %s\n' "$binary" >&2
    exit 1
  fi
  was_running=1
fi

tmp_binary=
switched=0
read -r file_mode file_uid file_gid < <(stat -c '%a %u %g' -- "$binary")
health_body=$(mktemp)

prepare_binary() {
  local source=$1 expected=$2 actual
  tmp_binary=$(mktemp -- "${binary%/*}/.new-checkin-release.XXXXXXXXXX") || return 1
  install -m "$file_mode" -o "$file_uid" -g "$file_gid" -- "$source" "$tmp_binary" || return 1
  actual=$(sha256sum < "$tmp_binary") || return 1
  [[ ${actual%% *} == "$expected" ]]
}

check_login() {
  local pid=$1 entry listen=127.0.0.1:8080 origin= access_required=1 code
  local -a headers=()
  while IFS= read -r -d '' entry; do
    case "$entry" in
      CHECKIN_ADDR=*) listen=${entry#*=} ;;
      CHECKIN_PUBLIC_ORIGIN=*) origin=${entry#*=} ;;
      CHECKIN_CF_ACCESS_REQUIRED=*) access_required=${entry#*=} ;;
    esac
  done < "/proc/$pid/environ" || return 1
  listen=${listen//[[:space:]]/}
  origin=${origin//[[:space:]]/}
  if [[ -n $origin ]]; then
    origin=${origin#https://}
    headers+=(-H "Host: ${origin%/}")
  fi
  code=$(curl --noproxy '*' --max-time 2 --silent --output "$health_body" --write-out '%{http_code}' \
    "${headers[@]}" "http://${listen:-127.0.0.1:8080}/login") || return 1
  if [[ -n $origin && $access_required != 0 ]]; then
    [[ $code == 403 ]] && grep -Fq '需要通过 Cloudflare Access 验证' "$health_body"
  else
    [[ $code == 200 ]] && grep -Fq 'name="password"' "$health_body"
  fi
}

wait_for_service() {
  local i pid
  for (( i=0; i<15; i++ )); do
    if systemctl is-active --quiet "$service" &&
       pid=$(systemctl show -p MainPID --value "$service") &&
       [[ $pid =~ ^[1-9][0-9]*$ && $binary -ef /proc/$pid/exe ]] &&
       check_login "$pid"; then
      return 0
    fi
    sleep 1
  done
  return 1
}

rollback() {
  prepare_binary "$backup/new_checkin" "$previous_checksum" &&
    mv -fT -- "$tmp_binary" "$binary" || return 1
  if (( was_running )); then
    systemctl restart "$service" && wait_for_service
  else
    systemctl stop "$service"
  fi
}

finish() {
  local status=$?
  trap - EXIT
  if (( status != 0 && switched )); then
    printf '%s\n' '发布失败，正在恢复旧二进制。' >&2
    if rollback; then
      printf '%s\n' '已回滚。' >&2
    else
      printf '自动回滚未完成，旧二进制位于 %s/new_checkin\n' "$backup" >&2
    fi
  fi
  rm -f -- "$health_body" "${tmp_binary:-}"
  exit "$status"
}
trap finish EXIT
trap 'exit 129' HUP
trap 'exit 130' INT
trap 'exit 143' TERM

if ! prepare_binary "$stage/new_checkin" "$checksum"; then
  printf '%s\n' '上传二进制校验失败。' >&2
  exit 1
fi
backup=$(mktemp -d -- "$backup_root/release-$(date -u +%Y%m%d-%H%M%S).XXXXXXXXXX")
cp -p -- "$binary" "$backup/new_checkin"
previous_checksum=$(sha256sum < "$backup/new_checkin")
previous_checksum=${previous_checksum%% *}
printf '旧二进制备份位于 %s\n' "$backup/new_checkin"

switched=1
mv -fT -- "$tmp_binary" "$binary"
if ! systemctl restart "$service" || ! wait_for_service; then
  printf '服务启动或登录页健康检查失败，查看日志请运行 sudo journalctl -u %s\n' "$service" >&2
  exit 1
fi
switched=0
printf '发布成功，%s 的登录入口通过健康检查。\n' "$service"
REMOTE
} | run_ssh 'sudo -n bash -s'
