// Package skill 是话痨的技能(skill)机制:每个技能相当于一个工具,由多模态
// 模型按需通过 JSON 协议调用。
//
// 服务端模型的 ChatML 模板缺失,走不了 Ollama 原生 tools/tool_calls,所以用
// 提示词约定:把可用技能说明写进 system prompt,模型需要时只输出一行
// {"tool":"<技能名>","arguments":{...}};本包解析、校验已注册技能并执行,
// 执行结果再交回模型生成最终回复。
package skill

import (
	"encoding/json"
	"fmt"
	"strings"
	"sync"
)

// Def 定义一个技能。
type Def struct {
	Name        string // 技能名(JSON 里 tool 字段)
	Description string // 何时调用(写进 system prompt)
	Params      string // 参数说明(写进 system prompt)
	Run         func(args map[string]any) (string, error)
}

// Call 是一次解析出的技能调用。
type Call struct {
	Name string
	Args map[string]any
}

// Registry 是已注册技能的集合(按注册顺序输出说明)。
type Registry struct {
	mu    sync.RWMutex
	order []string
	defs  map[string]*Def
}

// New 创建一个空注册表。
func New() *Registry {
	return &Registry{defs: make(map[string]*Def)}
}

// Register 注册技能(同名覆盖)。
func (r *Registry) Register(d Def) error {
	if d.Name == "" || d.Run == nil {
		return fmt.Errorf("skill 的 Name 与 Run 不能为空")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.defs[d.Name]; !ok {
		r.order = append(r.order, d.Name)
	}
	dd := d
	r.defs[d.Name] = &dd
	return nil
}

// Unregister 移除一个技能(不存在时忽略)。
func (r *Registry) Unregister(name string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, ok := r.defs[name]; !ok {
		return
	}
	delete(r.defs, name)
	for i, n := range r.order {
		if n == name {
			r.order = append(r.order[:i], r.order[i+1:]...)
			break
		}
	}
}

// Names 返回已注册的技能名(按注册顺序)。
func (r *Registry) Names() []string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return append([]string(nil), r.order...)
}

// Prompt 生成要拼进 system prompt 的技能说明;没有技能时返回空串。
func (r *Registry) Prompt() string {
	r.mu.RLock()
	defer r.mu.RUnlock()
	if len(r.order) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("可用技能(skill):按需调用。需要调用技能时,只输出一行 JSON,不要输出任何其他文字:\n")
	b.WriteString(`{"tool":"<技能名>","arguments":{...}}` + "\n")
	b.WriteString("普通回答时不要输出 JSON 工具调用。用户提出操作请求时必须调用对应技能,在技能返回结果前不要声称已完成。\n")
	for _, name := range r.order {
		d := r.defs[name]
		b.WriteString("- ")
		b.WriteString(d.Name)
		b.WriteString(": ")
		b.WriteString(d.Description)
		if d.Params != "" {
			b.WriteString(" 参数: ")
			b.WriteString(d.Params)
		}
		b.WriteString("\n")
	}
	return b.String()
}

// Parse 尝试把模型输出解析成技能调用。输出里包含一个含 "tool"(或 "name")
// 字段且技能已注册的 JSON 对象时才算调用(允许模型在 JSON 前后漏出点文字)。
func (r *Registry) Parse(text string) (Call, bool) {
	s := strings.TrimSpace(text)
	s = strings.TrimPrefix(s, "```json")
	s = strings.TrimPrefix(s, "```")
	s = strings.TrimSuffix(s, "```")
	s = strings.TrimSpace(s)
	i, j := strings.Index(s, "{"), strings.LastIndex(s, "}")
	if i < 0 || j <= i {
		return Call{}, false
	}
	s = s[i : j+1]
	var raw struct {
		Tool      string         `json:"tool"`
		Name      string         `json:"name"`
		Arguments map[string]any `json:"arguments"`
	}
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return Call{}, false
	}
	name := raw.Tool
	if name == "" {
		name = raw.Name
	}
	if name == "" {
		return Call{}, false
	}
	r.mu.RLock()
	_, ok := r.defs[name]
	r.mu.RUnlock()
	if !ok {
		return Call{}, false
	}
	if raw.Arguments == nil {
		raw.Arguments = map[string]any{}
	}
	return Call{Name: name, Args: raw.Arguments}, true
}

// Run 执行一次技能调用。
func (r *Registry) Run(c Call) (string, error) {
	r.mu.RLock()
	d := r.defs[c.Name]
	r.mu.RUnlock()
	if d == nil {
		return "", fmt.Errorf("未知技能 %q", c.Name)
	}
	out, err := d.Run(c.Args)
	if err != nil {
		return "", err
	}
	return out, nil
}
