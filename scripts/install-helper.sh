#!/bin/sh
# 安装 chatterbox-grab:root 所有 + CAP_SYS_ADMIN,放到 ~/.local/lib/chatterbox/。
# 权限放在 helper 这个独立文件上,升级主程序不会碰它、权限不会丢。
#
# 用法:scripts/install-helper.sh [helper 路径,默认 bin/chatterbox-grab]
# Steam Frame 上:先 `make frame`,再 `scripts/install-helper.sh bin/chatterbox-grab-frame`

set -eu
src=${1:-bin/chatterbox-grab}
dest="$HOME/.local/lib/chatterbox/chatterbox-grab"

[ -f "$src" ] || { echo "找不到 $src(先 make grab 或 make frame)" >&2; exit 1; }

install -d "$(dirname "$dest")"
sudo install -o root -g root -m 0755 "$src" "$dest"
sudo setcap cap_sys_admin+ep "$dest"
echo "已安装并授予 CAP_SYS_ADMIN: $dest"
