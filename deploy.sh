#!/usr/bin/env bash
set -euo pipefail

if [ "$#" -eq 0 ]; then
  echo "用法: $0 <server1> [server2 ...]" >&2
  echo "示例: $0 lzx001 lzx002 user@lzx003" >&2
  exit 1
fi

cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
build_dir=$(mktemp -d)
trap 'rm -rf -- "$build_dir"' EXIT
GOOS=linux GOARCH="${GOARCH:-amd64}" CGO_ENABLED=0 go build -trimpath -o "$build_dir/appnet" .
cp -- appctl.py "$build_dir/appctl"

# Receive both files as the SSH user before publishing either executable.
remote_install=$(cat <<'REMOTE'
set -eu
upload=$(mktemp -d)
trap 'rm -rf -- "$upload"' EXIT
tar -C "$upload" -xf - appnet appctl

sudo -n flock -x /usr/local/bin sh -eu -c '
  cd /usr/local/bin
  stage=$(mktemp -d .appctl-deploy.XXXXXX)
  trap "rm -rf -- \"$stage\"" EXIT
  install -o root -g root -m 0755 -- "$1/appnet" "$1/appctl" "$stage/"
  for tool in appnet appctl; do
    if [ -d "$tool" ]; then
      echo "/usr/local/bin/$tool 是目录，无法安装" >&2
      exit 1
    fi
  done
  if [ -e appnet ] || [ -L appnet ]; then
    ln -P -- appnet "$stage/old-appnet"
  fi
  mv -fT -- "$stage/appnet" appnet
  if ! mv -fT -- "$stage/appctl" appctl; then
    if [ -e "$stage/old-appnet" ] || [ -L "$stage/old-appnet" ]; then
      mv -fT -- "$stage/old-appnet" appnet
    else
      rm -f -- appnet
    fi
    exit 1
  fi
' sh "$upload"
REMOTE
)

failed=0
for host in "$@"; do
  echo "==> 开始部署到 $host"

  # Only the two executables are needed; omit macOS metadata and PAX headers.
  if COPYFILE_DISABLE=1 tar --format=ustar -C "$build_dir" -cf - appnet appctl | ssh -- "$host" "$remote_install"; then
    echo "==> $host 已安装 /usr/local/bin/appnet 和 /usr/local/bin/appctl"
  else
    echo "==> $host 部署失败" >&2
    failed=1
  fi
done

exit "$failed"
