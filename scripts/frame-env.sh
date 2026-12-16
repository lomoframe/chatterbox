#!/bin/sh
# Runs a command with the cgo environment pointed at a user-space ARM64 sysroot.
#
# 参照 govr 的 scripts/frame-env.sh。Steam Frame 交叉编译需要 sysroot 里有
# ARM64 的 vulkan headers/loader——从 Frame 上拷即可:
#
#   scp -r frame:/usr/include/vulkan ~/.local/aarch64-sysroot/usr/include/
#   scp frame:/usr/lib/libvulkan.so.1.4.309 ~/.local/aarch64-sysroot/usr/lib/
#   cd ~/.local/aarch64-sysroot/usr/lib &&
#       ln -sfn libvulkan.so.1.4.309 libvulkan.so.1 && ln -sfn libvulkan.so.1 libvulkan.so
#
# Usage: scripts/frame-env.sh [sysroot] command ...

set -eu

sysroot=${1:-}
[ $# -gt 0 ] && shift

if [ -n "$sysroot" ] && [ -d "$sysroot/usr/lib" ]; then
	CGO_CFLAGS="-O2 -g0 -ffunction-sections -fdata-sections -I$sysroot/usr/include"
	CGO_CXXFLAGS="-O2 -g0 -ffunction-sections -fdata-sections -I$sysroot/usr/include"
	CGO_LDFLAGS="-L$sysroot/usr/lib -Wl,-rpath-link,$sysroot/usr/lib -Wl,-rpath,\$ORIGIN -Wl,--gc-sections -Wl,--as-needed"
	PKG_CONFIG_SYSROOT_DIR="$sysroot"
	PKG_CONFIG_LIBDIR="$sysroot/usr/lib/pkgconfig:$sysroot/usr/share/pkgconfig"
	export CGO_CFLAGS CGO_CXXFLAGS CGO_LDFLAGS PKG_CONFIG_SYSROOT_DIR PKG_CONFIG_LIBDIR
fi

exec "$@"
