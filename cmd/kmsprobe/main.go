//go:build linux && (amd64 || arm64)

// Command kmsprobe 探测 DRM 显示输出,并采样若干次 vblank 的当前 framebuffer。
// 用于 Phase 0 真机验证 internal/kms(见 docs/capture-plan.md)。纯只读,不做任何模式设置。
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"chatterbox/internal/kms"
)

func main() {
	cardPath := flag.String("card", "", "DRM 设备节点(默认自动找第一个可用的 /dev/dri/cardN)")
	samples := flag.Int("samples", 8, "vblank 采样次数")
	flag.Parse()

	var (
		card *kms.Card
		path string
		err  error
	)
	if *cardPath != "" {
		path = *cardPath
		card, err = kms.Open(path)
	} else {
		card, path, err = kms.OpenFirst()
	}
	if err != nil {
		fatal(err)
	}
	defer card.Close()

	s, err := card.Scanout()
	if err != nil {
		fatal(err)
	}
	fmt.Printf("%s: crtc=%d(index %d) plane=%d %dx%d @ %.2f Hz\n",
		path, s.CRTC, s.CRTCIndex, s.Plane, s.Width, s.Height, s.Refresh)

	var prev time.Duration
	for i := range *samples {
		ts, err := card.WaitVblank(s)
		if err != nil {
			fatal(err)
		}
		fb, err := card.PlaneFB(s.Plane)
		if err != nil {
			fatal(err)
		}
		var gap time.Duration
		if i > 0 {
			gap = ts - prev
		}
		fmt.Printf("vblank %2d: t=%s  gap=%s  fb=%d\n",
			i, ts.Round(time.Microsecond), gap.Round(time.Microsecond), fb)
		prev = ts
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "kmsprobe:", err)
	os.Exit(1)
}
