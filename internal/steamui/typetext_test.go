package steamui

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

func TestTypeTextViaCDP(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	var typed string
	up := websocket.Upgrader{CheckOrigin: func(*http.Request) bool { return true }}
	mux := http.NewServeMux()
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
		mu.Lock()
		calls++
		if strings.Contains(expr, "insertText") {
			if i := strings.Index(expr, `const text = "`); i >= 0 {
				rest := expr[i+len(`const text = "`):]
				if j := strings.Index(rest, `"`); j >= 0 {
					typed = rest[:j]
				}
			}
		}
		mu.Unlock()
		val := `{"found":true,"visible":true,"tag":"INPUT","label":"搜索"}`
		_ = conn.WriteJSON(map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"result": map[string]any{"type": "string", "value": val},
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

	c := New(Config{Endpoint: srv.URL})
	res, err := c.TypeText(context.Background(), "怪物猎人", true)
	if err != nil {
		t.Fatalf("TypeText: %v", err)
	}
	if res.Tag != "INPUT" || res.Label != "搜索" || res.OverlayKey != "valve.steam.gamepadui.main" || !res.Visible {
		t.Errorf("TypeText result = %+v", res)
	}
	mu.Lock()
	defer mu.Unlock()
	if calls < 2 || typed != "怪物猎人" {
		t.Errorf("calls=%d typed=%q", calls, typed)
	}
	_ = io.Discard
}
