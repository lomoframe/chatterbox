package steamui

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/gorilla/websocket"
)

func TestDiscoverEndpoint(t *testing.T) {
	root := t.TempDir()
	proc := filepath.Join(root, "proc")
	if err := os.MkdirAll(filepath.Join(proc, "1234"), 0o755); err != nil {
		t.Fatal(err)
	}
	cmdline := "/home/steamos/steamwebhelper\x00--remote-debugging-address=127.0.0.1\x00--remote-debugging-port=18080\x00"
	if err := os.WriteFile(filepath.Join(proc, "1234", "cmdline"), []byte(cmdline), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := discoverEndpoint(proc); got != "http://127.0.0.1:18080" {
		t.Errorf("discoverEndpoint = %q", got)
	}
}

func TestClickViaCDP(t *testing.T) {
	var mu sync.Mutex
	calls := 0
	var clickSaw bool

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
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if err := conn.ReadJSON(&req); err != nil {
			return
		}
		expr, _ := req.Params["expression"].(string)
		mu.Lock()
		calls++
		isClick := strings.Contains(expr, `el.click();`)
		if isClick {
			clickSaw = true
		}
		mu.Unlock()
		var val string
		if isClick {
			val = `{"found":true,"clicked":true,"score":80,"label":"设置","visible":true}`
		} else if strings.Contains(expr, "设置") {
			val = `{"found":true,"score":80,"label":"设置","visible":true}`
		} else {
			val = `{"found":false,"visible":true}`
		}
		resp := map[string]any{
			"id": req.ID,
			"result": map[string]any{
				"result": map[string]any{"type": "string", "value": val},
			},
		}
		_ = conn.WriteJSON(resp)
	})
	var srv *httptest.Server
	mux.HandleFunc("/json/list", func(w http.ResponseWriter, r *http.Request) {
		wsURL := "ws://" + r.Host + "/devtools/page/main"
		_ = json.NewEncoder(w).Encode([]map[string]any{
			{
				"title":                "SteamVR",
				"type":                 "page",
				"url":                  "about:blank?createflags=2&vrOverlayKey=valve.steam.gamepadui.main",
				"webSocketDebuggerUrl": wsURL,
			},
			{
				"title":                "Other",
				"type":                 "page",
				"url":                  "about:blank?vrOverlayKey=other.target",
				"webSocketDebuggerUrl": "ws://" + r.Host + "/devtools/page/other",
			},
		})
	})
	srv = httptest.NewServer(mux)
	defer srv.Close()

	c := New(Config{Endpoint: srv.URL})
	targets, err := c.Targets(context.Background())
	if err != nil {
		t.Fatalf("Targets: %v", err)
	}
	if len(targets) != 1 || targets[0].OverlayKey != "valve.steam.gamepadui.main" {
		t.Fatalf("Targets = %+v", targets)
	}
	res, err := c.Click(context.Background(), "设置")
	if err != nil {
		t.Fatalf("Click: %v", err)
	}
	if res.Label != "设置" || res.OverlayKey != "valve.steam.gamepadui.main" || !res.Visible {
		t.Errorf("Result = %+v", res)
	}
	mu.Lock()
	if calls < 2 || !clickSaw {
		t.Errorf("CDP calls=%d clickSaw=%v", calls, clickSaw)
	}
	mu.Unlock()

	if _, err := c.Click(context.Background(), "不存在"); !errors.Is(err, ErrNotFound) {
		t.Errorf("未找到错误 = %v", err)
	}
}
