//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"chatterbox/internal/input"
	"chatterbox/internal/omni"
	"chatterbox/internal/skill"
)

func TestRegisterClickSkill(t *testing.T) {
	a := &App{skills: skill.New()}
	if err := a.registerClickSkill(); err != nil {
		t.Fatalf("registerClickSkill: %v", err)
	}
	p := a.skills.Prompt()
	for _, want := range []string{"click", "target", "点击"} {
		if !strings.Contains(p, want) {
			t.Errorf("技能说明缺少 %q:\n%s", want, p)
		}
	}
}

func TestParseLocateResult(t *testing.T) {
	cases := []struct {
		text  string
		found bool
		x, y  float64
	}{
		{`{"found":true,"x":476,"y":418,"label":"节奏光剑"}`, true, 476, 418},
		{"```json\n{\"found\":true,\"x\":1200,\"y\":-5,\"label\":\"a\"}\n```", true, 1000, 0},
		{`{"found":false}`, false, 0, 0},
	}
	for _, c := range cases {
		r, err := parseLocateResult(c.text)
		if err != nil {
			t.Errorf("parseLocateResult(%q): %v", c.text, err)
			continue
		}
		if r.Found != c.found || r.X != c.x || r.Y != c.y {
			t.Errorf("parseLocateResult(%q) = %+v", c.text, r)
		}
	}
	if _, err := parseLocateResult("not json"); err == nil {
		t.Error("非 JSON 应报错")
	}
}

func TestClickTargetX11(t *testing.T) {
	if os.Getenv("CHATTERBOX_X11_TEST") == "" {
		t.Skip("设置 CHATTERBOX_X11_TEST=1 且在 Xvfb(-noreset) 下运行")
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(raw, &req)
		// 第 1 次(X11)返回命中中心;若目标不存在则返回 found:false
		resp := `{"found":true,"x":500,"y":500,"label":"测试按钮"}`
		if strings.Contains(req.Prompt, "不存在") {
			resp = `{"found":false}`
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"response": resp})
	}))
	defer srv.Close()

	a := &App{
		locator: omni.New(omni.Config{BaseURL: srv.URL, Format: "json", MaxTokens: 120}),
		log:     log.New(io.Discard, "", 0),
	}
	out, err := a.clickTarget(context.Background(), "测试按钮")
	if err != nil {
		t.Fatalf("clickTarget: %v", err)
	}
	if !strings.Contains(out, "测试按钮") {
		t.Errorf("clickTarget = %q", out)
	}
	px, py, err := input.Pointer()
	if err != nil {
		t.Fatalf("Pointer: %v", err)
	}
	s, err := input.CaptureScreen()
	if err != nil {
		t.Fatalf("CaptureScreen: %v", err)
	}
	wantX, wantY := (s.Width-1)/2, (s.Height-1)/2
	t.Logf("screen %dx%d pointer (%d,%d) want approx (%d,%d)", s.Width, s.Height, px, py, wantX, wantY)
	if abs(px-wantX) > 3 || abs(py-wantY) > 3 {
		t.Errorf("点击位置 (%d,%d),期望约 (%d,%d)", px, py, wantX, wantY)
	}

	// 找不到目标时应报错
	if _, err := a.clickTarget(context.Background(), "不存在的按钮"); err == nil || !strings.Contains(err.Error(), "没有找到") {
		t.Errorf("未找到目标错误 = %v", err)
	}
}

func abs(x int) int {
	if x < 0 {
		return -x
	}
	return x
}
