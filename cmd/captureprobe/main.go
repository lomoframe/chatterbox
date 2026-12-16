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
	"runtime"
	"time"

	"chatterbox/internal/capture"
)

func main() {
	card := flag.String("card", "", "DRM 设备节点(默认自动找 /dev/dri/cardN)")
	eye := flag.String("eye", "none", "裁剪:left / right / none(整幅)")
	maxW := flag.Int("max", 1024, "输出最大宽度(像素)")
	flip := flag.Bool("flip", false, "把裁剪的画面旋转 180°(Frame 每眼画面是倒的,单眼裁剪时打开)")
	out := flag.String("out", "capture.png", "输出 PNG 路径")
	soak := flag.Int("soak", 0, "连续抓取 N 次做长跑/泄漏检查(0 = 只抓一帧)")
	sleepMS := flag.Int("sleep", 100, "soak 时每次间隔毫秒")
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

	if *soak > 0 {
		soakRun(c, *soak, *sleepMS)
		return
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

// soakRun 连续抓取 n 次,统计成功率、单次耗时、fd 数(泄漏检查)与堆内存。
// fd 检查看稳态:前几次抓取会各导入并缓存一个 VkImage(每个占一个 dma-buf fd),
// 预热后才开始对比。
func soakRun(c *capture.Capturer, n, sleepMS int) {
	fdBefore := countFDs()
	warmup := 5
	if warmup > n {
		warmup = n
	}
	fdWarm := -1
	var (
		ok, fail       int
		w, h           int
		totalDur       time.Duration
		minDur, maxDur time.Duration
	)
	start := time.Now()
	for i := 0; i < n; i++ {
		t := time.Now()
		fr, err := c.Grab()
		d := time.Since(t)
		if err != nil {
			fail++
			fmt.Fprintf(os.Stderr, "soak %d/%d: %v\n", i+1, n, err)
			if fail >= 5 {
				fmt.Fprintln(os.Stderr, "soak: 失败过多,中止")
				break
			}
		} else {
			ok++
			w, h = fr.Width, fr.Height
			totalDur += d
			if minDur == 0 || d < minDur {
				minDur = d
			}
			if d > maxDur {
				maxDur = d
			}
		}
		if i+1 == warmup {
			fdWarm = countFDs()
		}
		if sleepMS > 0 {
			time.Sleep(time.Duration(sleepMS) * time.Millisecond)
		}
	}
	elapsed := time.Since(start)
	var avg time.Duration
	if ok > 0 {
		avg = totalDur / time.Duration(ok)
	}
	fdAfter := countFDs()
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	fmt.Printf("soak: %d 次抓取,成功 %d,失败 %d,总用时 %s\n", n, ok, fail, elapsed.Round(time.Millisecond))
	if ok > 0 {
		fmt.Printf("  帧 %dx%d;单次耗时 平均 %s / 最小 %s / 最大 %s\n",
			w, h, avg.Round(time.Microsecond), minDur.Round(time.Microsecond), maxDur.Round(time.Microsecond))
	}
	fmt.Printf("  fd 数 起始 %d → 预热(%d 次)后 %d → 结束 %d;HeapAlloc %.1f MB\n",
		fdBefore, warmup, fdWarm, fdAfter, float64(ms.HeapAlloc)/1e6)
	if fail > 0 || (fdWarm >= 0 && fdAfter > fdWarm) {
		os.Exit(1)
	}
}

func countFDs() int {
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return -1
	}
	return len(ents)
}
