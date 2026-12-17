//go:build linux && (amd64 || arm64)

// Command clickprobe 验证通用界面点击:X11 截图 / qwen4 视觉定位 / XTest 点击。
//
//	clickprobe -shot /tmp/screen.png
//	clickprobe -locate "确定按钮"
//	clickprobe -click "第一个视频"
//	clickprobe -click-at 400,300
//	clickprobe -img /tmp/eye.png -locate "节奏光剑"
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	"image/png"
	"math"
	"os"
	"strconv"
	"strings"
	"time"

	"golang.org/x/image/draw"

	"chatterbox/internal/input"
	"chatterbox/internal/omni"
	"chatterbox/internal/steamui"
)

const locatePrompt = `你是界面视觉定位器。请在这张界面截图中找到用户描述的目标元素,输出它的中心点位置。
只输出 JSON 对象,不要解释:
{"found":true,"x":<0-1000的归一化横坐标>,"y":<0-1000的归一化纵坐标>,"label":"<图上识别到的文字或描述>"}
如果图里没有这个目标,输出 {"found":false}。`

type locateResult struct {
	Found bool    `json:"found"`
	X     float64 `json:"x"`
	Y     float64 `json:"y"`
	Label string  `json:"label"`
}

func main() {
	shotPath := flag.String("shot", "", "抓取 X11 屏幕并保存 PNG 到该路径")
	imgPath := flag.String("img", "", "用已有图片做视觉定位(替代 X11 截图)")
	locateTarget := flag.String("locate", "", "视觉定位目标")
	clickTarget := flag.String("click", "", "定位并在 X11 屏幕上点击目标")
	clickAt := flag.String("click-at", "", "直接点击 X11 坐标 x,y")
	cdpClick := flag.String("cdp-click", "", "通过 Steam 客户端 CDP 点击 SteamVR GamepadUI 元素")
	cdpList := flag.Bool("cdp-list", false, "列出 SteamVR GamepadUI CDP 页面")
	typeText := flag.String("type", "", "通过 XTest 向当前聚焦 X11 窗口输入文字(也支持中文)")
	enter := flag.Bool("enter", false, "与 -type 配合:输入后按回车")
	cdpType := flag.String("cdp-type", "", "通过 Steam 客户端 CDP 向当前聚焦 SteamVR 输入框输入文字")
	cdpSubmit := flag.Bool("cdp-submit", false, "与 -cdp-type 配合:输入后按回车")
	maxW := flag.Int("max-width", 1280, "送模型前截图最大宽度")
	flag.Parse()

	if *typeText != "" {
		if err := input.TypeText(*typeText); err != nil {
			fatal(err)
		}
		if *enter {
			if err := input.TypeText("\n"); err != nil {
				fatal(err)
			}
		}
		fmt.Printf("已输入 %q\n", *typeText)
		return
	}
	if *cdpType != "" {
		res, err := steamui.New(steamui.Config{}).TypeText(context.Background(), *cdpType, *cdpSubmit)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("已通过 CDP 输入 %q: overlay=%s tag=%s label=%q visible=%v\n",
			*cdpType, res.OverlayKey, res.Tag, res.Label, res.Visible)
		return
	}

	su := steamui.New(steamui.Config{})
	if *cdpList {
		ts, err := su.Targets(context.Background())
		if err != nil {
			fatal(err)
		}
		for _, t := range ts {
			fmt.Printf("%s | %s\n", t.OverlayKey, t.Title)
		}
		return
	}
	if *cdpClick != "" {
		res, err := su.Click(context.Background(), *cdpClick)
		if err != nil {
			fatal(err)
		}
		fmt.Printf("已点击 SteamVR「%s」 overlay=%s page=%q visible=%v score=%d\n",
			res.Label, res.OverlayKey, res.PageTitle, res.Visible, res.Score)
		return
	}
	if *shotPath != "" {
		s, err := input.CaptureScreen()
		if err != nil {
			fatal(err)
		}
		if err := os.WriteFile(*shotPath, encodePNG(s.RGBA(), 0), 0o644); err != nil {
			fatal(err)
		}
		fmt.Printf("X11 截图 %dx%d@(%d,%d) → %s\n", s.Width, s.Height, s.X, s.Y, *shotPath)
		return
	}
	if *clickAt != "" {
		parts := strings.Split(*clickAt, ",")
		if len(parts) != 2 {
			fatal(fmt.Errorf("-click-at 需要 x,y"))
		}
		x, err1 := strconv.Atoi(strings.TrimSpace(parts[0]))
		y, err2 := strconv.Atoi(strings.TrimSpace(parts[1]))
		if err1 != nil || err2 != nil {
			fatal(fmt.Errorf("-click-at 坐标无效"))
		}
		if err := input.Click(x, y); err != nil {
			fatal(err)
		}
		fmt.Printf("已点击 X11(%d,%d)\n", x, y)
		return
	}
	if *locateTarget == "" && *clickTarget == "" {
		fmt.Fprintln(os.Stderr, "clickprobe: 需要 -shot / -click-at / -locate / -click")
		os.Exit(2)
	}
	target := *locateTarget
	if target == "" {
		target = *clickTarget
	}

	var (
		imgPNG       []byte
		origW, origH int
		screen       *input.Screen
	)
	if *imgPath != "" {
		b, err := os.ReadFile(*imgPath)
		if err != nil {
			fatal(err)
		}
		imgPNG = b
		cfg, err := png.DecodeConfig(bytes.NewReader(b))
		if err != nil {
			fatal(err)
		}
		origW, origH = cfg.Width, cfg.Height
	} else {
		s, err := input.CaptureScreen()
		if err != nil {
			fatal(err)
		}
		screen = s
		origW, origH = s.Width, s.Height
		imgPNG = encodePNG(s.RGBA(), *maxW)
	}

	client := omni.New(omni.Config{
		Format:    "json",
		MaxTokens: 120,
		Options:   map[string]any{"temperature": 0.0},
	})
	t0 := time.Now()
	rep, err := client.Chat(context.Background(), []omni.Message{
		{Role: "system", Text: locatePrompt},
		{Role: "user", Text: "目标:" + target, Images: [][]byte{imgPNG}},
	})
	if err != nil {
		fatal(err)
	}
	r, err := parseLocate(rep.Text)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("定位(%s): %+v\n", time.Since(t0).Round(time.Millisecond), r)
	if r.Found {
		x := int(math.Round(r.X * float64(origW-1) / 1000))
		y := int(math.Round(r.Y * float64(origH-1) / 1000))
		if screen != nil {
			x += screen.X
			y += screen.Y
		}
		fmt.Printf("换算像素坐标:(%d,%d) / %dx%d\n", x, y, origW, origH)
		if *clickTarget != "" && screen != nil {
			if err := input.Click(x, y); err != nil {
				fatal(err)
			}
			fmt.Printf("已点击 X11(%d,%d)\n", x, y)
		}
	}
}

func parseLocate(text string) (locateResult, error) {
	s := strings.TrimSpace(text)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return locateResult{}, fmt.Errorf("定位结果不是 JSON:%q", text)
	}
	var r locateResult
	if err := json.Unmarshal([]byte(s[i:j+1]), &r); err != nil {
		return locateResult{}, fmt.Errorf("解析定位结果: %w", err)
	}
	return r, nil
}

func encodePNG(img image.Image, maxW int) []byte {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if maxW > 0 && w > maxW {
		h = int(math.Round(float64(h) * float64(maxW) / float64(w)))
		w = maxW
	}
	dst := image.NewRGBA(image.Rect(0, 0, w, h))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		fatal(err)
	}
	return buf.Bytes()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "clickprobe:", err)
	os.Exit(1)
}
