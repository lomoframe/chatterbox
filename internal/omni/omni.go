// Package omni 是内网多模态大模型(Ollama)客户端:文本(+画面帧)→ 回复。
//
// 走 Ollama 原生 /api/generate:自己拼 ChatML 提示词,支持按请求开/关
// thinking(think 字段)、附带 base64 图片(images 字段),并返回各阶段耗时
// 统计。默认模型为 qwen4:latest(支持 vision);语音识别已改为本地
// Paraformer(internal/asr),本包只负责看图对话。
//
// 为什么不用 /api/chat:服务端模型的 chat template 丢失(/api/show 里
// template 只有 "{{ .Prompt }}"),/api/chat 多轮时不会渲染
// <|im_start|>role 标记,模型看到的是无角色分隔的纯文本,于是会复读
// 上一条回复、无视新问题。手拼 ChatML 走 /api/generate 后多轮正常。
package omni

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

const (
	// DefaultBaseURL 是内网 Ollama 服务地址(Mac)。
	DefaultBaseURL = "http://192.168.1.39:11434"
	// DefaultModel 是内网部署的 Qwen4 多模态模型。
	DefaultModel = "qwen4:latest"
)

// Config 配置客户端。
type Config struct {
	BaseURL   string         // 空 = DefaultBaseURL
	Model     string         // 空 = DefaultModel
	Think     bool           // 是否开启 thinking(默认关,回复更快)
	MaxTokens int            // 限制回复 token 数(num_predict);0 = 不限
	Format    string         // Ollama 输出格式(如 "json");空 = 普通文本
	Options   map[string]any // 额外 Ollama options(如 temperature)
	HTTP      *http.Client   // 空 = 120s 超时的默认客户端
}

// Client 是 Qwen3-Omni(Ollama)客户端。
type Client struct {
	base      string
	model     string
	think     bool
	maxTokens int
	format    string
	options   map[string]any
	hc        *http.Client
}

// New 创建客户端。
func New(cfg Config) *Client {
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}
	if cfg.HTTP == nil {
		cfg.HTTP = &http.Client{Timeout: 120 * time.Second}
	}
	opts := make(map[string]any, len(cfg.Options))
	for k, v := range cfg.Options {
		opts[k] = v
	}
	return &Client{
		base:      strings.TrimRight(cfg.BaseURL, "/"),
		model:     cfg.Model,
		think:     cfg.Think,
		maxTokens: cfg.MaxTokens,
		format:    cfg.Format,
		options:   opts,
		hc:        cfg.HTTP,
	}
}

// Model 返回客户端使用的模型名。
func (c *Client) Model() string { return c.model }

// Message 是一条对话消息。Images 放图片原始字节(PNG/JPEG),仅 user 消息用。
type Message struct {
	Role   string // "system" | "user" | "assistant"
	Text   string
	Images [][]byte
}

// Stats 是 Ollama 返回的耗时与 token 统计。
type Stats struct {
	Total       time.Duration
	Load        time.Duration
	PromptEval  time.Duration
	Eval        time.Duration
	PromptCount int
	EvalCount   int
	DoneReason  string
}

// Reply 是一次 Chat 的回复。
type Reply struct {
	Text     string
	Thinking string // 仅 Think=true 时可能有内容
	Stats    Stats
}

type generateRequest struct {
	Model   string         `json:"model"`
	Prompt  string         `json:"prompt"`
	Images  []string       `json:"images,omitempty"`
	Stream  bool           `json:"stream"`
	Think   bool           `json:"think"`
	Format  string         `json:"format,omitempty"`
	Options map[string]any `json:"options,omitempty"`
}

type generateResponse struct {
	Response           string `json:"response"`
	Thinking           string `json:"thinking"`
	TotalDuration      int64  `json:"total_duration"`
	LoadDuration       int64  `json:"load_duration"`
	PromptEvalCount    int    `json:"prompt_eval_count"`
	PromptEvalDuration int64  `json:"prompt_eval_duration"`
	EvalCount          int    `json:"eval_count"`
	EvalDuration       int64  `json:"eval_duration"`
	DoneReason         string `json:"done_reason"`
	Error              string `json:"error"`
}

// buildPrompt 把消息拼成 Qwen3 的 ChatML 提示词,并收集图片。
func buildPrompt(msgs []Message) (prompt string, images [][]byte) {
	var b strings.Builder
	for _, m := range msgs {
		role := m.Role
		if role == "" {
			role = "user"
		}
		b.WriteString("<|im_start|>")
		b.WriteString(role)
		b.WriteString("\n")
		b.WriteString(m.Text)
		b.WriteString("<|im_end|>\n")
		for _, img := range m.Images {
			images = append(images, img)
		}
	}
	b.WriteString("<|im_start|>assistant\n")
	return b.String(), images
}

// cleanReply 去掉模型偶尔漏出的思考段/控制标记:
// 正常 think=false 不应有 </think>,但实测该量化模型偶尔把思考内容混进正文。
func cleanReply(s string) string {
	if i := strings.LastIndex(s, "</think>"); i >= 0 {
		s = s[i+len("</think>"):]
	}
	if i := strings.Index(s, "<think>"); i >= 0 {
		if j := strings.Index(s, "</think>"); j > i {
			s = s[:i] + s[j+len("</think>"):]
		} else {
			s = s[:i]
		}
	}
	s = strings.ReplaceAll(s, "<|im_end|>", "")
	return strings.TrimSpace(s)
}

// Chat 发送一次非流式对话请求。
func (c *Client) Chat(ctx context.Context, msgs []Message) (*Reply, error) {
	prompt, images := buildPrompt(msgs)
	req := generateRequest{Model: c.model, Prompt: prompt, Stream: false, Think: c.think, Format: c.format}
	if c.maxTokens > 0 || len(c.options) > 0 {
		req.Options = make(map[string]any, len(c.options)+1)
		for k, v := range c.options {
			req.Options[k] = v
		}
		if c.maxTokens > 0 {
			req.Options["num_predict"] = c.maxTokens
		}
	}
	for _, img := range images {
		req.Images = append(req.Images, base64.StdEncoding.EncodeToString(img))
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/generate", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	resp, err := c.hc.Do(httpReq)
	if err != nil {
		return nil, fmt.Errorf("请求 Ollama: %w", err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return nil, fmt.Errorf("读取 Ollama 应答: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Ollama 返回 HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var out generateResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("解析 Ollama 应答: %w", err)
	}
	if out.Error != "" {
		return nil, fmt.Errorf("Ollama: %s", out.Error)
	}
	return &Reply{
		Text:     cleanReply(out.Response),
		Thinking: out.Thinking,
		Stats: Stats{
			Total:       time.Duration(out.TotalDuration),
			Load:        time.Duration(out.LoadDuration),
			PromptEval:  time.Duration(out.PromptEvalDuration),
			Eval:        time.Duration(out.EvalDuration),
			PromptCount: out.PromptEvalCount,
			EvalCount:   out.EvalCount,
			DoneReason:  out.DoneReason,
		},
	}, nil
}
