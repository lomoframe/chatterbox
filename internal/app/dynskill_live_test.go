//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"chatterbox/internal/pipe"
	"chatterbox/internal/skill"
)

// TestCreateSkillLive 验证“自行生成技能”完整链路:
// 语音要求创建一个组合技能 → qwen4 路由到 create_skill → 校验并挂起确认 →
// 用户说“确定” → 持久化并注册 → 新技能出现在技能表且可调用。
func TestCreateSkillLive(t *testing.T) {
	if os.Getenv("CHATTERBOX_LIVE") == "" {
		t.Skip("设置 CHATTERBOX_LIVE=1 才跑真实链路的测试")
	}
	file := filepath.Join(t.TempDir(), "custom_skills.json")
	a, err := New(Config{NoScreen: true, CustomSkillsFile: file})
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

	ctx, cancel := context.WithTimeout(context.Background(), 180*time.Second)
	defer cancel()
	say := func(text string) {
		t.Helper()
		speech44, err := a.tts.Synthesize(text)
		if err != nil {
			t.Fatalf("合成测试语音: %v", err)
		}
		if err := a.handleUtterance(ctx, resample16k(speech44)); err != nil {
			t.Fatalf("handleUtterance(%q): %v", text, err)
		}
	}

	say("创建一个技能，以后我说B站搜索就打开B站并搜索我指定的内容")
	label := a.ops.PendingLabel()
	if !strings.HasPrefix(label, "创建技能 ") {
		t.Fatalf("未挂起创建技能确认, pending=%q, history=%+v", label, a.history)
	}
	name := strings.TrimSpace(strings.TrimPrefix(label, "创建技能 "))
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Fatalf("确认前不应写入技能文件: %v", err)
	}
	t.Logf("待确认技能名:%s", name)

	say("确定")
	if a.ops.PendingLabel() != "" {
		t.Errorf("确认后仍有待确认操作: %q", a.ops.PendingLabel())
	}
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatalf("确认后应写入技能文件: %v", err)
	}
	if !strings.Contains(string(b), name) {
		t.Errorf("技能文件未包含 %q: %s", name, b)
	}
	if _, ok := a.skills.Parse(`{"tool":"` + name + `","arguments":{"query":"怪物猎人"}}`); !ok {
		t.Errorf("确认后技能未注册: %q", name)
	}
	out, err := a.skills.Run(skill.Call{Name: "list_skills", Args: map[string]any{}})
	if err != nil || !strings.Contains(out, name) {
		t.Errorf("list_skills = %q, %v", out, err)
	}
	t.Logf("已创建技能:%s / list_skills:%s", name, out)
}
