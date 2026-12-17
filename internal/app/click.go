//go:build linux && (amd64 || arm64)

package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/png"
	"math"
	"strings"

	"golang.org/x/image/draw"

	"chatterbox/internal/input"
	"chatterbox/internal/omni"
	"chatterbox/internal/skill"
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

// registerClickSkill 注册通用界面点击技能(截图 → 视觉定位 → 鼠标点击)。
func (a *App) registerClickSkill() error {
	return a.skills.Register(skill.Def{
		Name:        "click",
		Description: "根据当前屏幕画面识别内容并点击指定界面元素(链接、视频、按钮、菜单、图标、游戏卡片、SteamVR 库/菜单/键盘等)。用户说“点击/点一下/点开/打开某个项目”时调用。",
		Params:      `{"target": "<要点击的内容描述,如 第一个视频、确定按钮、设置图标>"}`,
		Run: func(args map[string]any) (string, error) {
			target := strings.TrimSpace(fmt.Sprint(args["target"]))
			if target == "" || target == "<nil>" {
				return "", fmt.Errorf("缺少 target 参数")
			}
			return a.clickTarget(context.Background(), target)
		},
	})
}

// locateTarget 让 qwen4 在当前图片里定位 target,返回 0-1000 归一化坐标。
func (a *App) locateTarget(ctx context.Context, imgPNG []byte, target string) (locateResult, error) {
	lc := a.locator
	if lc == nil {
		lc = a.omni
	}
	if lc == nil {
		return locateResult{}, fmt.Errorf("模型客户端未初始化")
	}
	rep, err := lc.Chat(ctx, []omni.Message{
		{Role: "system", Text: locatePrompt},
		{Role: "user", Text: "目标:" + target, Images: [][]byte{imgPNG}},
	})
	if err != nil {
		return locateResult{}, err
	}
	return parseLocateResult(rep.Text)
}

func parseLocateResult(text string) (locateResult, error) {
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
		return locateResult{}, fmt.Errorf("解析定位结果: %w(%q)", err, text)
	}
	if !r.Found {
		return r, nil
	}
	if r.X < 0 {
		r.X = 0
	} else if r.X > 1000 {
		r.X = 1000
	}
	if r.Y < 0 {
		r.Y = 0
	} else if r.Y > 1000 {
		r.Y = 1000
	}
	return r, nil
}

// encodeScaledPNG 把图片按 maxW 等比降采样后编码成 PNG。
func encodeScaledPNG(img image.Image, maxW int) ([]byte, int, int, error) {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	dw, dh := w, h
	if maxW > 0 && dw > maxW {
		dh = int(math.Round(float64(h) * float64(maxW) / float64(w)))
		dw = maxW
	}
	if dh < 1 {
		dh = 1
	}
	dst := image.NewRGBA(image.Rect(0, 0, dw, dh))
	draw.CatmullRom.Scale(dst, dst.Bounds(), img, b, draw.Over, nil)
	var buf bytes.Buffer
	if err := png.Encode(&buf, dst); err != nil {
		return nil, 0, 0, err
	}
	return buf.Bytes(), dw, dh, nil
}

// clickTarget 在当前界面上找到并点击 target:优先抓 X11 桌面(Chrome/2D 窗口
// 坐标精确),找不到再回退到 VR 眼图定位。
func (a *App) clickTarget(ctx context.Context, target string) (string, error) {
	var screen *input.Screen
	if s, err := input.CaptureScreen(); err == nil {
		screen = s
		pngBytes, _, _, eerr := encodeScaledPNG(s.RGBA(), 1280)
		if eerr != nil {
			a.log.Printf("X11 截图编码失败: %v", eerr)
		} else if loc, lerr := a.locateTarget(ctx, pngBytes, target); lerr != nil {
			a.log.Printf("X11 画面视觉定位失败: %v", lerr)
		} else if loc.Found {
			relX := int(math.Round(loc.X * float64(s.Width-1) / 1000))
			relY := int(math.Round(loc.Y * float64(s.Height-1) / 1000))
			x, y := s.X+relX, s.Y+relY
			if err := input.Click(x, y); err != nil {
				return "", fmt.Errorf("点击「%s」失败: %w", target, err)
			}
			label := strings.TrimSpace(loc.Label)
			if label == "" {
				label = target
			}
			a.log.Printf("点击 %q → 「%s」 X11(%d,%d) 窗口 %dx%d@(%d,%d)", target, label, x, y, s.Width, s.Height, s.X, s.Y)
			return fmt.Sprintf("已点击「%s」", label), nil
		} else {
			a.log.Printf("X11 画面未找到 %q", target)
		}
	} else {
		a.log.Printf("X11 截屏不可用: %v", err)
	}

	// SteamVR 原生界面:通过 Steam 客户端的 CDP 在 GamepadUI 页面里点击。
	if a.steamUI != nil {
		if res, serr := a.steamUI.Click(ctx, target); serr == nil {
			a.log.Printf("点击 %q → SteamVR「%s」 overlay=%s page=%q visible=%v",
				target, res.Label, res.OverlayKey, res.PageTitle, res.Visible)
			return fmt.Sprintf("已点击「%s」", res.Label), nil
		} else if !errors.Is(serr, steamui.ErrNotFound) && !errors.Is(serr, steamui.ErrNoTargets) {
			a.log.Printf("SteamVR CDP 点击失败: %v", serr)
		}
	}

	// 回退:对当前 VR 眼图做视觉定位;若识别到画面上的文字标签,再按标签去 SteamVR DOM 里点。
	if len(a.lastShotPNG) == 0 {
		return "", fmt.Errorf("当前画面上没有找到「%s」", target)
	}
	loc, err := a.locateTarget(ctx, a.lastShotPNG, target)
	if err != nil {
		return "", fmt.Errorf("定位「%s」失败: %w", target, err)
	}
	if !loc.Found {
		return "", fmt.Errorf("当前画面上没有找到「%s」", target)
	}
	if a.steamUI != nil {
		label := strings.TrimSpace(loc.Label)
		if label != "" && !strings.EqualFold(label, target) {
			if res, serr := a.steamUI.Click(ctx, label); serr == nil {
				a.log.Printf("点击 %q → 视觉标签「%s」 → SteamVR「%s」 overlay=%s", target, label, res.Label, res.OverlayKey)
				return fmt.Sprintf("已点击「%s」", res.Label), nil
			}
		}
	}
	if err := a.clickVR(loc, screen); err != nil {
		return "", err
	}
	label := strings.TrimSpace(loc.Label)
	if label == "" {
		label = target
	}
	return fmt.Sprintf("已点击「%s」", label), nil
}

// clickVR 处理 X11 窗口里找不到、但 VR 眼图里能识别到的目标。
// 目前 VR 原生界面(SteamVR dashboard/游戏库卡片等)没有可用的输入注入通道;
// X11 里可见的 2D 窗口(如 Chrome)已经在前面用窗口截图 + XTest 精确点击。
func (a *App) clickVR(loc locateResult, _ *input.Screen) error {
	label := strings.TrimSpace(loc.Label)
	if label == "" {
		label = "目标"
	}
	a.log.Printf("VR 眼图识别到「%s」(%.0f,%.0f),但不在 X11 窗口中,无法注入点击", label, loc.X, loc.Y)
	return fmt.Errorf("在 VR 画面识别到「%s」,但它是 SteamVR 原生界面,当前还不支持点击 VR 内部界面", label)
}
