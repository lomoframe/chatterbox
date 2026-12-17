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

	"chatterbox/internal/steamui"
)

func TestClickTargetSteamVR(t *testing.T) {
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
		var val string
		if strings.Contains(expr, `el.click();`) {
			val = `{"found":true,"clicked":true,"score":80,"label":"收藏","visible":true}`
		} else if strings.Contains(expr, "收藏") {
			val = `{"found":true,"score":80,"label":"收藏","visible":true}`
		} else {
			val = `{"found":false,"visible":true}`
		}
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
			"url":                  "about:blank?v=1&vrOverlayKey=valve.steam.gamepadui.main",
			"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/page/main",
		}})
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	a := &App{
		steamUI: steamui.New(steamui.Config{Endpoint: srv.URL}),
		log:     log.New(io.Discard, "", 0),
	}
	out, err := a.clickTarget(context.Background(), "收藏")
	if err != nil {
		t.Fatalf("clickTarget: %v", err)
	}
	if out != "已点击「收藏」" {
		t.Errorf("clickTarget = %q", out)
	}
}
