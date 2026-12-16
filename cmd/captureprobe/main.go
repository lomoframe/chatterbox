//go:build linux && (amd64 || arm64)

// Command captureprobe 抓一帧扫描画面并写成 PNG,用于 Phase 0 真机验证
// internal/capture。Steam Frame 上(SteamVR 运行时):
//
//	captureprobe -eye right -max 1024 -out ~/eye.png
package main

import (
	"flag"
	"fmt"
	"image"
	"image/png"
	"os"

	"chatterbox/internal/capture"
)

func main() {
	card := flag.String("card", "", "DRM 设备节点(默认自动找 /dev/dri/cardN)")
	eye := flag.String("eye", "none", "裁剪:left / right / none(整幅)")
	maxW := flag.Int("max", 1024, "输出最大宽度(像素)")
	flip := flag.Bool("flip", false, "把裁剪的画面旋转 180°(Frame 每眼画面是倒的,单眼裁剪时打开)")
	out := flag.String("out", "capture.png", "输出 PNG 路径")
	flag.Parse()

	c, err := capture.New(capture.Config{CardPath: *card, MaxWidth: *maxW, Flip180: *flip})
	if err != nil {
		fatal(err)
	}
	defer c.Close()
	s := c.Scanout()
	fmt.Printf("扫描输出: crtc=%d plane=%d %dx%d @ %.2f Hz\n",
		s.CRTC, s.Plane, s.Width, s.Height, s.Refresh)

	switch *eye {
	case "left":
		c.SetCrop(image.Rect(0, 0, s.Width/2, s.Height))
	case "right":
		c.SetCrop(image.Rect(s.Width/2, 0, s.Width, s.Height))
	case "none", "":
	default:
		fatal(fmt.Errorf("未知 -eye %q(可选 left/right/none)", *eye))
	}

	fr, err := c.Grab()
	if err != nil {
		fatal(err)
	}
	nonBlack := 0
	for i := 0; i+3 < len(fr.Pix); i += 4 {
		if fr.Pix[i] != 0 || fr.Pix[i+1] != 0 || fr.Pix[i+2] != 0 {
			nonBlack++
		}
	}
	fmt.Printf("抓到 %dx%d(%d 字节),非黑像素 %d/%d\n", fr.Width, fr.Height, len(fr.Pix), nonBlack, fr.Width*fr.Height)

	img := &image.RGBA{
		Pix:    fr.Pix,
		Stride: fr.Width * 4,
		Rect:   image.Rect(0, 0, fr.Width, fr.Height),
	}
	f, err := os.Create(*out)
	if err != nil {
		fatal(err)
	}
	if err := png.Encode(f, img); err != nil {
		_ = f.Close()
		fatal(err)
	}
	if err := f.Close(); err != nil {
		fatal(err)
	}
	fmt.Println("已写出", *out)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "captureprobe:", err)
	os.Exit(1)
}
