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
			"response": "你好",
			"thinking": "",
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
	if gotMethod != http.MethodPost || gotPath != "/api/generate" {
		t.Errorf("请求 %s %s,期望 POST /api/generate", gotMethod, gotPath)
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
	wantPrompt := "<|im_start|>system\n你是话痨<|im_end|>\n" +
		"<|im_start|>user\n画面里是什么?<|im_end|>\n" +
		"<|im_start|>assistant\n"
	if gotBody["prompt"] != wantPrompt {
		t.Errorf("prompt = %q,期望 ChatML %q", gotBody["prompt"], wantPrompt)
	}
	images, _ := gotBody["images"].([]any)
	if len(images) != 1 {
		t.Fatalf("images 数量 %d,期望 1", len(images))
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
		_, _ = io.WriteString(w, `{"response":"ok","done":true}`)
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

func TestCleanReply(t *testing.T) {
	cases := []struct{ in, want string }{
		{"你好呀", "你好呀"},
		{"思考过程\n</think>\n\n最终回答", "最终回答"},
		{"<think>思考</think>回答", "回答"},
		{"<think>没闭合的思考", ""},
		{"回答<|im_end|>", "回答"},
		{strings.Repeat("字", 10), strings.Repeat("字", 10)},
	}
	for _, c := range cases {
		if got := cleanReply(c.in); got != c.want {
			t.Errorf("cleanReply(%q) = %q,期望 %q", c.in, got, c.want)
		}
	}
}

func TestBuildPromptMultiTurn(t *testing.T) {
	prompt, images := buildPrompt([]Message{
		{Role: "system", Text: "sys"},
		{Role: "user", Text: "q1"},
		{Role: "assistant", Text: "a1"},
		{Role: "user", Text: "q2", Images: [][]byte{[]byte("img1"), []byte("img2")}},
	})
	want := "<|im_start|>system\nsys<|im_end|>\n" +
		"<|im_start|>user\nq1<|im_end|>\n" +
		"<|im_start|>assistant\na1<|im_end|>\n" +
		"<|im_start|>user\nq2<|im_end|>\n" +
		"<|im_start|>assistant\n"
	if prompt != want {
		t.Errorf("prompt =\n%q\n期望\n%q", prompt, want)
	}
	if len(images) != 2 {
		t.Errorf("images 数量 %d,期望 2", len(images))
	}
}

// TestLiveMultiTurn 验证多轮对话不会复读上一条回复(/api/chat 曾因缺
// ChatML 模板导致模型复读)。设置 OMNI_LIVE=1 才跑。
func TestLiveMultiTurn(t *testing.T) {
	if os.Getenv("OMNI_LIVE") == "" {
		t.Skip("设置 OMNI_LIVE=1 才跑内网实时测试")
	}
	c := New(Config{MaxTokens: 80})
	hist := []Message{{Role: "system", Text: "你是话痨,用简体中文简短回答,一句话。"}}
	qs := []string{"1+1等于几?", "中国的首都是哪里?", "太阳从哪边升起?"}
	prev := ""
	for _, q := range qs {
		msgs := append(append([]Message{}, hist...), Message{Role: "user", Text: q})
		rep, err := c.Chat(context.Background(), msgs)
		if err != nil {
			t.Fatalf("第 %d 轮 Chat: %v", len(hist)/2+1, err)
		}
		t.Logf("%s => %s (pc=%d, ev=%d)", q, rep.Text, rep.Stats.PromptCount, rep.Stats.EvalCount)
		if strings.TrimSpace(rep.Text) == "" {
			t.Errorf("第 %d 轮回复为空", len(hist)/2+1)
		}
		if rep.Text == prev {
			t.Errorf("第 %d 轮回复与上轮完全重复: %q", len(hist)/2+1, rep.Text)
		}
		prev = rep.Text
		hist = append(hist, Message{Role: "user", Text: q}, Message{Role: "assistant", Text: rep.Text})
	}
}

func TestMaxTokens(t *testing.T) {
	var gotOptions map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body map[string]any
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		gotOptions, _ = body["options"].(map[string]any)
		_, _ = io.WriteString(w, `{"response":"ok","done":true}`)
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
