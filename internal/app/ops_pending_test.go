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
	"time"

	"chatterbox/internal/omni"
	"chatterbox/internal/ops"
	"chatterbox/internal/skill"
)

func TestHandlePendingClose(t *testing.T) {
	root := t.TempDir()
	mustWrite := func(path, content string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	desk := filepath.Join(root, "applications")
	mustWrite(filepath.Join(desk, "com.google.Chrome.desktop"), "[Desktop Entry]\nType=Application\nName=Google Chrome\nExec=/usr/bin/flatpak run --command=/app/bin/chrome com.google.Chrome @@u %U @@\n", 0o644)
	steamRoot := filepath.Join(root, "steam")
	mustWrite(filepath.Join(steamRoot, "steamapps", ".keep"), "", 0o644)
	killLog := filepath.Join(root, "flatpak.log")
	flatpak := filepath.Join(root, "flatpak.sh")
	mustWrite(flatpak, "#!/bin/sh\nprintf '%s\\n' \"$*\" >> '"+killLog+"'\nif [ \"$1\" = \"ps\" ]; then echo com.google.Chrome; fi\n", 0o755)

	o := ops.New(ops.Config{
		Home:        root,
		DesktopDirs: []string{desk},
		SteamRoot:   steamRoot,
		ProcDir:     filepath.Join(root, "proc"),
		GioBin:      "/bin/true",
		FlatpakBin:  flatpak,
		SteamBin:    "/bin/true",
		StopWait:    20 * time.Millisecond,
	})
	r := skill.New()
	if err := o.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}

	// 假模型:按提示词里的"用户回答"返回 confirm/cancel/other
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Prompt string `json:"prompt"`
		}
		_ = json.Unmarshal(raw, &req)
		resp := "other"
		switch {
		case strings.Contains(req.Prompt, "用户回答:就是啊"):
			resp = "confirm"
		case strings.Contains(req.Prompt, "用户回答:取消"):
			resp = "cancel"
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"response": resp})
	}))
	defer srv.Close()

	a := &App{
		ops:  o,
		omni: omni.New(omni.Config{BaseURL: srv.URL}),
		log:  log.New(io.Discard, "", 0),
	}
	ctx := context.Background()
	askClose := func() {
		t.Helper()
		if _, err := r.Run(skill.Call{Name: "close_app", Args: map[string]any{"name": "Chrome"}}); err != nil {
			t.Fatalf("close_app: %v", err)
		}
	}

	askClose()
	if reply, done := a.handlePending(ctx, "就是啊"); !done || reply != "已关闭 Google Chrome" {
		t.Fatalf("确认 = %q, %v", reply, done)
	}
	if b, _ := os.ReadFile(killLog); !strings.Contains(string(b), "kill com.google.Chrome") {
		t.Errorf("未调用 flatpak kill: %s", b)
	}

	askClose()
	if reply, done := a.handlePending(ctx, "取消"); !done || reply != "好的,已取消关闭 Google Chrome。" {
		t.Fatalf("取消 = %q, %v", reply, done)
	}
	if o.PendingLabel() != "" {
		t.Errorf("取消后仍有挂起操作: %q", o.PendingLabel())
	}

	askClose()
	if reply, done := a.handlePending(ctx, "今天天气怎么样"); done || reply != "" {
		t.Fatalf("无关语句 = %q, %v", reply, done)
	}
	if o.PendingLabel() != "" {
		t.Errorf("无关语句后仍有挂起操作: %q", o.PendingLabel())
	}
}
