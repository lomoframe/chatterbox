// Package omni 是内网 Qwen3-Omni(Ollama)客户端:文本(+画面帧)→ 回复。
//
// 走 Ollama 原生 /api/chat:支持按请求开/关 thinking(think 字段)、user 消息
// 内嵌 base64 图片(images 字段),并返回各阶段耗时统计(实测:think=false 时
// 单轮约 2.4s,think=true 约 30s,所以客户端默认关闭 thinking)。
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
	// DefaultModel 是内网部署的 Qwen3-Omni 模型。
	DefaultModel = "ninjasatwork/qwen3-omni-abliterated:30b"
)

// Config 配置客户端。
type Config struct {
	BaseURL   string       // 空 = DefaultBaseURL
	Model     string       // 空 = DefaultModel
	Think     bool         // 是否开启 thinking(默认关:实测关 ≈2.4s,开 ≈30s)
	MaxTokens int          // 限制回复 token 数(num_predict);0 = 不限
	HTTP      *http.Client // 空 = 120s 超时的默认客户端
}

// Client 是 Qwen3-Omni(Ollama)客户端。
type Client struct {
	base      string
	model     string
	think     bool
	maxTokens int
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
	return &Client{
		base:      strings.TrimRight(cfg.BaseURL, "/"),
		model:     cfg.Model,
		think:     cfg.Think,
		maxTokens: cfg.MaxTokens,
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

type chatMessage struct {
	Role    string   `json:"role"`
	Content string   `json:"content"`
	Images  []string `json:"images,omitempty"`
}

type chatRequest struct {
	Model    string         `json:"model"`
	Messages []chatMessage  `json:"messages"`
	Stream   bool           `json:"stream"`
	Think    bool           `json:"think"`
	Options  map[string]any `json:"options,omitempty"`
}

type chatResponse struct {
	Message struct {
		Role     string `json:"role"`
		Content  string `json:"content"`
		Thinking string `json:"thinking"`
	} `json:"message"`
	TotalDuration      int64  `json:"total_duration"`
	LoadDuration       int64  `json:"load_duration"`
	PromptEvalCount    int    `json:"prompt_eval_count"`
	PromptEvalDuration int64  `json:"prompt_eval_duration"`
	EvalCount          int    `json:"eval_count"`
	EvalDuration       int64  `json:"eval_duration"`
	DoneReason         string `json:"done_reason"`
	Error              string `json:"error"`
}

// Chat 发送一次非流式对话请求。
func (c *Client) Chat(ctx context.Context, msgs []Message) (*Reply, error) {
	req := chatRequest{Model: c.model, Stream: false, Think: c.think}
	if c.maxTokens > 0 {
		req.Options = map[string]any{"num_predict": c.maxTokens}
	}
	for _, m := range msgs {
		cm := chatMessage{Role: m.Role, Content: m.Text}
		for _, img := range m.Images {
			cm.Images = append(cm.Images, base64.StdEncoding.EncodeToString(img))
		}
		req.Messages = append(req.Messages, cm)
	}
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.base+"/api/chat", bytes.NewReader(body))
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
	var out chatResponse
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("解析 Ollama 应答: %w", err)
	}
	if out.Error != "" {
		return nil, fmt.Errorf("Ollama: %s", out.Error)
	}
	return &Reply{
		Text:     out.Message.Content,
		Thinking: out.Message.Thinking,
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
