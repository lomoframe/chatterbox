//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"chatterbox/internal/input"
	"chatterbox/internal/skill"
	"chatterbox/internal/steamui"
)

// registerTypeTextSkill 注册“替代键盘输入”技能:向当前输入框写入一段文字。
func (a *App) registerTypeTextSkill() error {
	return a.skills.Register(skill.Def{
		Name:        "type_text",
		Description: "在当前聚焦的输入框里输入一段文字(替代键盘打字)。用户说“输入/打字/键入/填写某段文字”时调用;如果用户提到输入框位置(如“在搜索框里输入…”),把该描述填进 target 先点击聚焦。",
		Params:      `{"text":"<要输入的文字>","target":"<可选:先点击的输入框或位置>","submit":"<可选:true 表示输完按回车提交>"}`,
		Run: func(args map[string]any) (string, error) {
			text := argText(args, "text")
			if text == "" {
				return "", fmt.Errorf("缺少 text 参数")
			}
			target := argText(args, "target")
			submit := argBool(args["submit"])
			return a.typeText(context.Background(), text, target, submit)
		},
	})
}

func argText(args map[string]any, key string) string {
	v, ok := args[key]
	if !ok || v == nil {
		return ""
	}
	s := fmt.Sprint(v)
	if s == "<nil>" {
		return ""
	}
	return s
}

func argBool(v any) bool {
	if v == nil {
		return false
	}
	switch x := v.(type) {
	case bool:
		return x
	case string:
		b, _ := strconv.ParseBool(strings.TrimSpace(strings.ToLower(x)))
		return b
	case float64:
		return x != 0
	case int:
		return x != 0
	}
	return false
}

// typeText 优先通过 SteamVR GamepadUI CDP 写入当前聚焦输入框;否则用 XTest
// 向当前聚焦的 X11 窗口注入文本(支持中文/大写/回车)。
func (a *App) typeText(ctx context.Context, text, target string, submit bool) (string, error) {
	if target != "" {
		if _, err := a.clickTarget(ctx, target); err != nil {
			return "", fmt.Errorf("先点击输入框「%s」失败: %w", target, err)
		}
	}
	if a.steamUI != nil {
		if res, err := a.steamUI.TypeText(ctx, text, submit); err == nil {
			a.log.Printf("type_text → SteamVR「%s」 overlay=%s tag=%s visible=%v submit=%v",
				res.Label, res.OverlayKey, res.Tag, res.Visible, submit)
			return typeReply(text, submit), nil
		} else if !errors.Is(err, steamui.ErrNotFound) && !errors.Is(err, steamui.ErrNoTargets) {
			a.log.Printf("SteamVR CDP 输入失败: %v", err)
		}
	}
	if err := input.TypeText(text); err != nil {
		return "", fmt.Errorf("输入文字失败: %w", err)
	}
	if submit {
		if err := input.TypeText("\n"); err != nil {
			return "", fmt.Errorf("回车提交失败: %w", err)
		}
	}
	a.log.Printf("type_text → X11 %q submit=%v", text, submit)
	return typeReply(text, submit), nil
}

func typeReply(text string, submit bool) string {
	if submit {
		return "已输入「" + text + "」并回车"
	}
	return "已输入「" + text + "」"
}
