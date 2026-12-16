package omni

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestChatRequestAndReply(t *testing.T) {
	img := []byte("fakepngbytes")
	var gotPath, gotMethod string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath, gotMethod = r.URL.Path, r.Method
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &gotBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{
			"message": {"role": "assistant", "content": "你好", "thinking": ""},
			"done": true,
			"done_reason": "stop",
			"total_duration": 2400000000,
			"load_duration": 47000000,
			"prompt_eval_count": 1090,
			"prompt_eval_duration": 1600000000,
			"eval_count": 63,
			"eval_duration": 690000000
		}`)
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, Think: false})
	rep, err := c.Chat(context.Background(), []Message{
		{Role: "system", Text: "你是话痨"},
		{Role: "user", Text: "画面里是什么?", Images: [][]byte{img}},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if gotMethod != http.MethodPost || gotPath != "/api/chat" {
		t.Errorf("请求 %s %s,期望 POST /api/chat", gotMethod, gotPath)
	}
	if gotBody["model"] != DefaultModel {
		t.Errorf("model = %v,期望 %s", gotBody["model"], DefaultModel)
	}
	if gotBody["stream"] != false {
		t.Errorf("stream = %v,期望 false", gotBody["stream"])
	}
	if gotBody["think"] != false {
		t.Errorf("think = %v,期望 false", gotBody["think"])
	}
	msgs, _ := gotBody["messages"].([]any)
	if len(msgs) != 2 {
		t.Fatalf("messages 数量 %d,期望 2", len(msgs))
	}
	user, _ := msgs[1].(map[string]any)
	images, _ := user["images"].([]any)
	if len(images) != 1 {
		t.Fatalf("user images 数量 %d,期望 1", len(images))
	}
	if images[0] != base64.StdEncoding.EncodeToString(img) {
		t.Errorf("images[0] 与 base64 编码不一致")
	}

	if rep.Text != "你好" {
		t.Errorf("Text = %q", rep.Text)
	}
	if rep.Stats.Total.Seconds() != 2.4 || rep.Stats.PromptCount != 1090 || rep.Stats.EvalCount != 63 {
		t.Errorf("Stats = %+v", rep.Stats)
	}
	if rep.Stats.DoneReason != "stop" {
		t.Errorf("DoneReason = %q", rep.Stats.DoneReason)
	}
}

func TestThinkFlag(t *testing.T) {
	var think any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		think = body["think"]
		_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, Think: true})
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Text: "hi"}}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if think != true {
		t.Errorf("think = %v,期望 true", think)
	}
}

func TestHTTPError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":"model not found"}`)
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL})
	_, err := c.Chat(context.Background(), []Message{{Role: "user", Text: "hi"}})
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") || !strings.Contains(err.Error(), "model not found") {
		t.Errorf("err = %v,期望含 HTTP 500 与错误正文", err)
	}
}

func TestErrorFieldIn200(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"error":"something"}`)
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL})
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Text: "hi"}}); err == nil || !strings.Contains(err.Error(), "something") {
		t.Errorf("err = %v,期望含 error 字段内容", err)
	}
}

func TestMaxTokens(t *testing.T) {
	var gotOptions map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		gotOptions, _ = body["options"].(map[string]any)
		_, _ = io.WriteString(w, `{"message":{"role":"assistant","content":"ok"},"done":true}`)
	}))
	defer srv.Close()

	c := New(Config{BaseURL: srv.URL, MaxTokens: 123})
	if _, err := c.Chat(context.Background(), []Message{{Role: "user", Text: "hi"}}); err != nil {
		t.Fatalf("Chat: %v", err)
	}
	if gotOptions["num_predict"] != float64(123) {
		t.Errorf("options.num_predict = %v,期望 123", gotOptions["num_predict"])
	}
}

// TestLive 直连内网 Ollama;未设置 OMNI_LIVE=1 时跳过(会加载模型,耗时数秒)。
func TestLive(t *testing.T) {
	if os.Getenv("OMNI_LIVE") == "" {
		t.Skip("设置 OMNI_LIVE=1 才跑内网实时测试")
	}
	c := New(Config{})
	rep, err := c.Chat(context.Background(), []Message{
		{Role: "user", Text: "只回复两个字:你好"},
	})
	if err != nil {
		t.Fatalf("Chat: %v", err)
	}
	t.Logf("回复 %q,耗时 %s(prompt %d tokens, eval %d tokens)",
		rep.Text, rep.Stats.Total, rep.Stats.PromptCount, rep.Stats.EvalCount)
	if strings.TrimSpace(rep.Text) == "" {
		t.Error("回复为空")
	}
}
