// Package dynskill 让模型在运行时创建/管理自定义组合技能(宏)。
//
// 自定义技能由已有操作步骤组成(open_app/open_game/open_url/search_web/click/
// set_language),参数用 {{param}} 占位,持久化到 ~/.local/share/chatterbox/
// custom_skills.json;创建/更新/删除都需要用户语音确认后生效。
package dynskill

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"chatterbox/internal/skill"
)

// Config 是动态技能管理器配置。
type Config struct {
	File    string // 持久化文件;空 = ~/.local/share/chatterbox/custom_skills.json
	Confirm func(label string, run func() (string, error))
}

// Manager 管理自定义组合技能。
type Manager struct {
	cfg      Config
	reg      *skill.Registry
	reserved map[string]bool

	mu   sync.Mutex
	defs map[string]macro
}

type macro struct {
	Name        string            `json:"name"`
	Description string            `json:"description"`
	Params      map[string]string `json:"params,omitempty"`
	Steps       []step            `json:"steps"`
}

type step struct {
	Tool      string         `json:"tool"`
	Arguments map[string]any `json:"arguments,omitempty"`
}

type skillFile struct {
	Version int     `json:"version"`
	Skills  []macro `json:"skills"`
}

var (
	nameRe        = regexp.MustCompile(`^[a-z][a-z0-9_]{1,40}$`)
	identRe       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	placeholderRe = regexp.MustCompile(`\{\{\s*([A-Za-z0-9_]+)\s*\}\}`)
)

var allowedStepTools = map[string]bool{
	"open_app":     true,
	"open_game":    true,
	"open_url":     true,
	"search_web":   true,
	"click":        true,
	"type_text":    true,
	"set_language": true,
}

var requiredStepArg = map[string]string{
	"open_app":     "name",
	"open_game":    "name",
	"open_url":     "url",
	"search_web":   "query",
	"click":        "target",
	"type_text":    "text",
	"set_language": "language",
}

var managementSkills = map[string]bool{
	"create_skill": true,
	"delete_skill": true,
	"list_skills":  true,
}

// New 创建管理器。
func New(cfg Config) *Manager {
	if cfg.File == "" {
		home, _ := os.UserHomeDir()
		cfg.File = filepath.Join(home, ".local", "share", "chatterbox", "custom_skills.json")
	}
	return &Manager{cfg: cfg, defs: map[string]macro{}, reserved: map[string]bool{}}
}

// Register 加载已保存的自定义技能,并注册动态技能管理技能(create_skill/delete_skill/list_skills)。
func (m *Manager) Register(r *skill.Registry) error {
	if r == nil {
		return fmt.Errorf("registry 不能为空")
	}
	m.mu.Lock()
	m.reg = r
	for _, n := range r.Names() {
		m.reserved[n] = true
	}
	for n := range managementSkills {
		m.reserved[n] = true
	}
	loaded := m.load()
	m.mu.Unlock()

	for _, mac := range loaded {
		mac := mac
		if err := validateMacro(&mac); err != nil {
			continue
		}
		if m.isReserved(mac.Name) {
			continue
		}
		m.mu.Lock()
		m.defs[mac.Name] = mac
		m.mu.Unlock()
		if err := m.registerMacro(mac); err != nil {
			return err
		}
	}

	defs := []skill.Def{
		{
			Name:        "create_skill",
			Description: "新增/创建自定义组合技能(宏),把已有操作串成一个常用流程。用户说“创建一个技能/新增技能/以后我说XX就帮我做YY”时调用。步骤 arguments 用 {{参数名}} 引用参数;允许的步骤工具: open_app, open_game, open_url, search_web, click, type_text, set_language(close_app/close_game 需要单独确认,不能放进组合)。创建前需要用户确认,确认后立即持久化生效。示例: 用户说“创建一个技能,以后我说B站搜XX就打开B站搜索”,则 name=bilibili_search, description=\"打开哔哩哔哩并搜索指定内容\", params={\"query\":\"搜索内容\"}, steps=[{\"tool\":\"open_url\",\"arguments\":{\"url\":\"https://www.bilibili.com\"}},{\"tool\":\"search_web\",\"arguments\":{\"query\":\"{{query}}\"}}]。",
			Params:      `{"name":"<英文小写工具名,如 bilibili_search>","description":"<何时使用的中文说明>","params":{"<参数名>":"<参数说明>"},"steps":[{"tool":"<允许的工具名>","arguments":{...}}]}`,
			Run:         m.handleCreate,
		},
		{
			Name:        "delete_skill",
			Description: "删除一个之前创建的自定义组合技能。用户说“删除技能/删掉某个自定义技能”时调用;删除前需要用户确认。",
			Params:      `{"name":"<自定义技能名>"}`,
			Run:         m.handleDelete,
		},
		{
			Name:        "list_skills",
			Description: "列出当前已有的自定义组合技能。用户问“有哪些自定义技能/你会哪些新技能”时调用。",
			Params:      `{}`,
			Run:         m.handleList,
		},
	}
	for _, d := range defs {
		if err := r.Register(d); err != nil {
			return err
		}
	}
	m.mu.Lock()
	for n := range managementSkills {
		m.reserved[n] = true
	}
	m.mu.Unlock()
	return nil
}

func (m *Manager) isReserved(name string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reserved[name]
}

func (m *Manager) load() []macro {
	b, err := os.ReadFile(m.cfg.File)
	if err != nil || len(strings.TrimSpace(string(b))) == 0 {
		return nil
	}
	var f skillFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil
	}
	return f.Skills
}

func (m *Manager) saveLocked() error {
	names := make([]string, 0, len(m.defs))
	for n := range m.defs {
		names = append(names, n)
	}
	sort.Strings(names)
	f := skillFile{Version: 1}
	for _, n := range names {
		f.Skills = append(f.Skills, m.defs[n])
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(m.cfg.File), 0o755); err != nil {
		return err
	}
	tmp := m.cfg.File + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, m.cfg.File)
}

func validateMacro(mac *macro) error {
	mac.Name = strings.TrimSpace(mac.Name)
	if !nameRe.MatchString(mac.Name) {
		return fmt.Errorf("技能名 %q 不合法,需为小写英文开头、只含小写字母数字下划线(2-41 字符),如 bilibili_search", mac.Name)
	}
	mac.Description = oneLine(mac.Description)
	if mac.Description == "" {
		return fmt.Errorf("description 不能为空")
	}
	if len([]rune(mac.Description)) > 240 {
		return fmt.Errorf("description 过长(最多 240 字)")
	}
	if len(mac.Params) > 10 {
		return fmt.Errorf("参数过多(最多 10 个)")
	}
	for k, v := range mac.Params {
		if !identRe.MatchString(k) {
			return fmt.Errorf("参数名 %q 不合法,需为英文字母/数字/下划线且不以数字开头", k)
		}
		d := oneLine(v)
		if d == "" {
			d = "参数 " + k
		}
		if len([]rune(d)) > 100 {
			return fmt.Errorf("参数 %s 的说明过长(最多 100 字)", k)
		}
		mac.Params[k] = d
	}
	if len(mac.Steps) == 0 {
		return fmt.Errorf("steps 不能为空,至少需要 1 个操作步骤")
	}
	if len(mac.Steps) > 10 {
		return fmt.Errorf("步骤过多(最多 10 步)")
	}
	for i := range mac.Steps {
		st := &mac.Steps[i]
		st.Tool = strings.TrimSpace(st.Tool)
		if !allowedStepTools[st.Tool] {
			if st.Tool == "close_app" || st.Tool == "close_game" {
				return fmt.Errorf("第 %d 步: %s 需要单独语音确认,暂不支持放进组合技能", i+1, st.Tool)
			}
			return fmt.Errorf("第 %d 步: 不支持的工具 %q(允许: open_app, open_game, open_url, search_web, click, type_text, set_language)", i+1, st.Tool)
		}
		if st.Arguments == nil {
			st.Arguments = map[string]any{}
		}
		if key, ok := requiredStepArg[st.Tool]; ok {
			v, exists := st.Arguments[key]
			if !exists || strings.TrimSpace(fmt.Sprint(v)) == "" || fmt.Sprint(v) == "<nil>" {
				return fmt.Errorf("第 %d 步 %s 缺少 %s 参数", i+1, st.Tool, key)
			}
		}
		refs := map[string]bool{}
		collectPlaceholders(st.Arguments, refs)
		for k := range refs {
			if _, ok := mac.Params[k]; !ok {
				return fmt.Errorf("第 %d 步引用了未声明的参数 {{%s}}(请在 params 中声明)", i+1, k)
			}
		}
	}
	return nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(strings.TrimSpace(s)), " ")
}

func collectPlaceholders(v any, out map[string]bool) {
	switch x := v.(type) {
	case string:
		for _, m := range placeholderRe.FindAllStringSubmatch(x, -1) {
			out[m[1]] = true
		}
	case map[string]any:
		for _, vv := range x {
			collectPlaceholders(vv, out)
		}
	case []any:
		for _, vv := range x {
			collectPlaceholders(vv, out)
		}
	}
}

func (m *Manager) registerMacro(mac macro) error {
	if m.reg == nil {
		return fmt.Errorf("registry 未初始化")
	}
	paramsPrompt := ""
	if len(mac.Params) > 0 {
		b, err := json.Marshal(mac.Params)
		if err == nil {
			paramsPrompt = string(b)
		}
	}
	macCopy := mac
	return m.reg.Register(skill.Def{
		Name:        mac.Name,
		Description: mac.Description + " (自定义组合技能)",
		Params:      paramsPrompt,
		Run: func(args map[string]any) (string, error) {
			return m.runMacro(macCopy, args)
		},
	})
}

func (m *Manager) runMacro(mac macro, args map[string]any) (string, error) {
	vals := make(map[string]string, len(mac.Params))
	for k, desc := range mac.Params {
		v, ok := args[k]
		s := ""
		if ok && v != nil {
			s = strings.TrimSpace(fmt.Sprint(v))
		}
		if s == "" || s == "<nil>" {
			return "", fmt.Errorf("技能 %s 缺少参数 %s(%s)", mac.Name, k, desc)
		}
		vals[k] = s
	}
	var outs []string
	for i, st := range mac.Steps {
		sub := substituteValue(st.Arguments, vals)
		subArgs, _ := sub.(map[string]any)
		if subArgs == nil {
			subArgs = map[string]any{}
		}
		out, err := m.reg.Run(skill.Call{Name: st.Tool, Args: subArgs})
		if err != nil {
			return "", fmt.Errorf("技能 %s 第 %d 步(%s)失败: %w", mac.Name, i+1, st.Tool, err)
		}
		if s := strings.TrimSpace(out); s != "" {
			outs = append(outs, s)
		}
	}
	if len(outs) == 0 {
		return "已执行自定义技能「" + mac.Name + "」", nil
	}
	return strings.Join(outs, "；"), nil
}

func substituteValue(v any, vals map[string]string) any {
	switch x := v.(type) {
	case string:
		return placeholderRe.ReplaceAllStringFunc(x, func(match string) string {
			mm := placeholderRe.FindStringSubmatch(match)
			if len(mm) == 2 {
				if val, ok := vals[mm[1]]; ok {
					return val
				}
			}
			return match
		})
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, vv := range x {
			out[k] = substituteValue(vv, vals)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, vv := range x {
			out[i] = substituteValue(vv, vals)
		}
		return out
	default:
		return v
	}
}

func (m *Manager) handleCreate(args map[string]any) (string, error) {
	raw, err := json.Marshal(args)
	if err != nil {
		return "", fmt.Errorf("create_skill 参数错误: %w", err)
	}
	var mac macro
	if err := json.Unmarshal(raw, &mac); err != nil {
		return "", fmt.Errorf("create_skill 参数格式错误(需要 name/description/params/steps): %w", err)
	}
	if err := validateMacro(&mac); err != nil {
		return "", err
	}
	if m.isReserved(mac.Name) {
		return "", fmt.Errorf("技能名 %q 已被内置技能占用,请换一个名字", mac.Name)
	}
	m.mu.Lock()
	_, exists := m.defs[mac.Name]
	m.mu.Unlock()
	action := "创建"
	label := "创建技能 " + mac.Name
	if exists {
		action = "更新"
		label = "更新技能 " + mac.Name
	}
	if m.cfg.Confirm == nil {
		return "", fmt.Errorf("确认机制未配置")
	}
	macCopy := mac
	m.cfg.Confirm(label, func() (string, error) {
		return m.applyUpsert(macCopy, action)
	})
	return fmt.Sprintf("尚未%s技能 %s。请先简短询问用户“确定要%s技能 %s 吗？”,用途:%s。等待用户确认,不要声称已经完成。",
		action, mac.Name, action, mac.Name, mac.Description), nil
}

func (m *Manager) applyUpsert(mac macro, action string) (string, error) {
	m.mu.Lock()
	old, had := m.defs[mac.Name]
	m.defs[mac.Name] = mac
	err := m.saveLocked()
	if err != nil {
		if had {
			m.defs[mac.Name] = old
		} else {
			delete(m.defs, mac.Name)
		}
		m.mu.Unlock()
		return "", fmt.Errorf("保存自定义技能失败: %w", err)
	}
	m.mu.Unlock()
	if err := m.registerMacro(mac); err != nil {
		return "", err
	}
	return fmt.Sprintf("已%s技能「%s」", action, mac.Name), nil
}

func (m *Manager) handleDelete(args map[string]any) (string, error) {
	name := strings.TrimSpace(fmt.Sprint(args["name"]))
	if name == "" || name == "<nil>" {
		return "", fmt.Errorf("缺少 name 参数")
	}
	m.mu.Lock()
	_, ok := m.defs[name]
	m.mu.Unlock()
	if !ok {
		return "没有找到自定义技能「" + name + "」", nil
	}
	if m.cfg.Confirm == nil {
		return "", fmt.Errorf("确认机制未配置")
	}
	label := "删除技能 " + name
	m.cfg.Confirm(label, func() (string, error) { return m.applyDelete(name) })
	return fmt.Sprintf("尚未删除技能 %s。请先简短询问用户“确定要删除技能 %s 吗？”,等待用户确认,不要声称已经删除。", name, name), nil
}

func (m *Manager) applyDelete(name string) (string, error) {
	m.mu.Lock()
	old, ok := m.defs[name]
	if !ok {
		m.mu.Unlock()
		return "没有找到自定义技能「" + name + "」", nil
	}
	delete(m.defs, name)
	err := m.saveLocked()
	if err != nil {
		m.defs[name] = old
		m.mu.Unlock()
		return "", fmt.Errorf("保存自定义技能失败: %w", err)
	}
	m.mu.Unlock()
	if m.reg != nil {
		m.reg.Unregister(name)
	}
	return "已删除技能「" + name + "」", nil
}

func (m *Manager) handleList(args map[string]any) (string, error) {
	m.mu.Lock()
	names := make([]string, 0, len(m.defs))
	for n := range m.defs {
		names = append(names, n)
	}
	sort.Strings(names)
	defs := make([]macro, 0, len(names))
	for _, n := range names {
		defs = append(defs, m.defs[n])
	}
	m.mu.Unlock()
	if len(defs) == 0 {
		return "当前没有自定义技能。", nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "自定义技能共 %d 个:", len(defs))
	for _, d := range defs {
		fmt.Fprintf(&b, " %s(%s)", d.Name, d.Description)
		if len(d.Params) > 0 {
			ks := make([]string, 0, len(d.Params))
			for k := range d.Params {
				ks = append(ks, k)
			}
			sort.Strings(ks)
			b.WriteString(" 参数:")
			b.WriteString(strings.Join(ks, ","))
		}
		b.WriteString(";")
	}
	return strings.TrimSuffix(b.String(), ";"), nil
}
