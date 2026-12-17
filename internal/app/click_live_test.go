//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"os"
	"testing"
	"time"

	"chatterbox/internal/pipe"
)

// TestClickSkillLive 验证语音对话链路里的 CDP 点击:
// 合成"点击收藏/所有游戏" → ASR → 路由到 click 技能 → SteamVR GamepadUI CDP
// 点击对应库分类标签 → 回复 → TTS 播放;最后检查 SteamVR 页面选中标签是否变化。
// 需要 CHATTERBOX_LIVE=1、内网 omni、本地 ASR/TTS、PipeWire,以及 SteamVR CDP。
func TestClickSkillLive(t *testing.T) {
	if os.Getenv("CHATTERBOX_LIVE") == "" {
		t.Skip("设置 CHATTERBOX_LIVE=1 才跑真实链路的测试")
	}
	a, err := New(Config{NoScreen: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()
	pl, err := pipe.OpenPlayer(a.cfg.Player)
	if err != nil {
		t.Fatalf("OpenPlayer: %v", err)
	}
	defer pl.Close()
	a.play = pl

	ctx, cancel := context.WithTimeout(context.Background(), 120*time.Second)
	defer cancel()
	const mainKey = "valve.steam.gamepadui.main"
	selectedExpr := `(()=>{const e=[...document.querySelectorAll('[role=tab]')].find(e=>e.getAttribute('aria-selected')==='true');return e?e.innerText.split('\n')[0].trim():'';})()`
	orig, err := a.steamUI.Eval(ctx, mainKey, selectedExpr)
	if err != nil {
		t.Fatalf("读取 SteamVR 页面失败(需要 SteamVR/Steam CDP): %v", err)
	}
	if orig == "" {
		t.Fatalf("SteamVR 主页面没有库分类标签(当前不在库页面?)")
	}
	target := "收藏"
	if orig == target {
		target = "所有游戏"
	}
	t.Logf("SteamVR 当前选中标签:%q,准备点击:%q", orig, target)

	speech44, err := a.tts.Synthesize("点击" + target)
	if err != nil {
		t.Fatalf("合成测试语音: %v", err)
	}
	if err := a.handleUtterance(ctx, resample16k(speech44)); err != nil {
		t.Fatalf("handleUtterance: %v", err)
	}
	if len(a.history) < 2 {
		t.Fatalf("历史条数 %d,期望至少 2", len(a.history))
	}
	t.Logf("听到: %s", a.history[len(a.history)-2].Text)
	t.Logf("回复: %s", a.history[len(a.history)-1].Text)

	got, err := a.steamUI.Eval(ctx, mainKey, selectedExpr)
	if err != nil {
		t.Fatalf("再次读取 SteamVR 页面: %v", err)
	}
	if got != target {
		t.Errorf("点击后选中的 SteamVR 标签 = %q,期望 %q(历史:%+v)", got, target, a.history)
	} else {
		t.Logf("SteamVR 选中标签已从 %q 变为 %q", orig, got)
	}

	// 恢复测试前的标签
	if _, err := a.steamUI.Click(ctx, orig); err != nil {
		t.Logf("恢复标签 %q 失败: %v", orig, err)
	}
}
