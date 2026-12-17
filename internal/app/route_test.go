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
	"path/filepath"
	"strings"
	"testing"

	"chatterbox/internal/omni"
	"chatterbox/internal/ops"
	"chatterbox/internal/skill"
)

func TestRouteOperation(t *testing.T) {
	root := t.TempDir()
	desk := filepath.Join(root, "applications")
	if err := os.MkdirAll(desk, 0o755); err != nil {
		t.Fatal(err)
	}
	desktop := filepath.Join(desk, "com.google.Chrome.desktop")
	content := "[Desktop Entry]\nType=Application\nName=Google Chrome\nExec=/usr/bin/flatpak run --command=/app/bin/chrome com.google.Chrome @@u %U @@\n"
	if err := os.WriteFile(desktop, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	steamRoot := filepath.Join(root, "steam")
	if err := os.MkdirAll(filepath.Join(steamRoot, "steamapps"), 0o755); err != nil {
		t.Fatal(err)
	}
	gioLog := filepath.Join(root, "gio.log")
	gio := filepath.Join(root, "gio.sh")
	script := "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '" + gioLog + "'\n"
	if err := os.WriteFile(gio, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	o := ops.New(ops.Config{
		Home:        root,
		DesktopDirs: []string{desk},
		SteamRoot:   steamRoot,
		ProcDir:     filepath.Join(root, "proc"),
		GioBin:      gio,
		FlatpakBin:  "/bin/true",
		SteamBin:    "/bin/true",
	})
	r := skill.New()
	if err := o.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}

	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		raw, _ := io.ReadAll(req.Body)
		_ = json.Unmarshal(raw, &gotBody)
		_, _ = io.WriteString(w, `{"response":"{\"tool\":\"open_app\",\"arguments\":{\"name\":\"Chrome\"}}"}`)
	}))
	defer srv.Close()

	a := &App{
		ops:    o,
		skills: r,
		router: omni.New(omni.Config{BaseURL: srv.URL, Format: "json", MaxTokens: 80, Options: map[string]any{"temperature": 0.0}}),
		log:    log.New(io.Discard, "", 0),
	}
	call, _, ok := a.routeOperation(context.Background(), "打开浏览器")
	if !ok || call.Name != "open_app" {
		t.Fatalf("routeOperation = %+v, %v", call, ok)
	}
	if gotBody["format"] != "json" {
		t.Errorf("router format = %v,期望 json", gotBody["format"])
	}
	opts, _ := gotBody["options"].(map[string]any)
	if opts["temperature"] != 0.0 {
		t.Errorf("router temperature = %v,期望 0", opts["temperature"])
	}
	out, err := r.Run(call)
	if err != nil || !strings.Contains(out, "已打开 Google Chrome") {
		t.Fatalf("Run: %q, %v", out, err)
	}

	// 普通聊天:模型返回空 tool,不应触发技能
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, _ = io.WriteString(w, `{"response":"{\"tool\":\"\"}"}`)
	}))
	defer srv2.Close()
	a.router = omni.New(omni.Config{BaseURL: srv2.URL, Format: "json"})
	if _, _, ok := a.routeOperation(context.Background(), "今天天气怎么样"); ok {
		t.Errorf("普通聊天不应路由到技能")
	}
}
