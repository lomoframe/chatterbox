//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gorilla/websocket"

	"chatterbox/internal/skill"
	"chatterbox/internal/steamui"
)

func TestTypeTextSkillCDP(t *testing.T) {
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
	sawInsert := false
	mux.HandleFunc("/devtools/page/main", func(w http.ResponseWriter, r *http.Request) {
		conn, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		defer conn.Close()
		var req struct {
			ID     int            `json:"id"`
			Params map[string]any `json:"params"`
		}
		if err := conn.ReadJSON(&req); err != nil {
			return
		}
		expr, _ := req.Params["expression"].(string)
		if strings.Contains(expr, "insertText") {
			sawInsert = true
		}
		_ = conn.WriteJSON(map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"result": map[string]any{"type": "string", "value": `{"found":true,"visible":true,"tag":"INPUT","label":"搜索"}`},
			},
		})
	})
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode([]map[string]any{{
			"title":                "SteamVR",
			"type":                 "page",
			"url":                  "about:blank?vrOverlayKey=valve.steam.gamepadui.main",
			"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/page/main",
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	a := &App{
		skills:  skill.New(),
		steamUI: steamui.New(steamui.Config{Endpoint: srv.URL}),
		log:     log.New(io.Discard, "", 0),
	}
	if err := a.registerTypeTextSkill(); err != nil {
		t.Fatalf("registerTypeTextSkill: %v", err)
	}
	if !strings.Contains(a.skills.Prompt(), "type_text") {
		t.Errorf("技能提示缺少 type_text")
	}
	out, err := a.skills.Run(skill.Call{Name: "type_text", Args: map[string]any{"text": "怪物猎人", "submit": true}})
	if err != nil {
		t.Fatalf("type_text: %v", err)
	}
	if !strings.Contains(out, "怪物猎人") || !strings.Contains(out, "回车") {
		t.Errorf("type_text out = %q", out)
	}
	if !sawInsert {
		t.Errorf("没有走 CDP 文本插入")
	}
}

func TestArgBool(t *testing.T) {
	cases := []struct {
		v    any
		want bool
	}{
		{true, true}, {"true", true}, {"1", true}, {"yes", false}, {"false", false}, {false, false}, {nil, false}, {float64(1), true},
	}
	for _, c := range cases {
		if got := argBool(c.v); got != c.want {
			t.Errorf("argBool(%#v) = %v,期望 %v", c.v, got, c.want)
		}
	}
	_ = context.Background()
}
