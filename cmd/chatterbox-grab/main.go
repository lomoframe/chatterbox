//go:build linux && (amd64 || arm64)

// Command chatterbox-grab 是话痨唯一的特权小组件:root 所有 + CAP_SYS_ADMIN,
// 装在 ~/.local/lib/chatterbox/。它只做一件事:把 framebuffer id 变成 dmabuf,
// 经 stdin 的 socketpair 交给主程序(见 internal/grab)。
package main

import (
	"fmt"
	"os"

	"chatterbox/internal/grab"
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "chatterbox-grab: 由主程序以 `chatterbox-grab <card 路径>` 启动,经 stdin 通信")
		os.Exit(2)
	}
	if err := grab.Serve(os.Args[1], 0); err != nil {
		fmt.Fprintln(os.Stderr, "chatterbox-grab:", err)
		os.Exit(1)
	}
}
