package dynskill

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"chatterbox/internal/skill"
)

func registerFakePrimitives(r *skill.Registry, log *[]string) {
	mk := func(name string, fn func(args map[string]any) (string, error)) {
		_ = r.Register(skill.Def{Name: name, Description: name, Run: fn})
	}
	mk("open_url", func(a map[string]any) (string, error) {
		*log = append(*log, "open_url:"+toString(a["url"]))
		return "已在 Chrome 打开 " + toString(a["url"]), nil
	})
	mk("search_web", func(a map[string]any) (string, error) {
		*log = append(*log, "search_web:"+toString(a["query"]))
		return "已在 Chrome 搜索「" + toString(a["query"]) + "」", nil
	})
	mk("click", func(a map[string]any) (string, error) {
		*log = append(*log, "click:"+toString(a["target"]))
		return "已点击「" + toString(a["target"]) + "」", nil
	})
	for _, n := range []string{"open_app", "open_game", "close_app", "close_game", "set_language"} {
		name := n
		mk(name, func(a map[string]any) (string, error) {
			*log = append(*log, name)
			return "ok " + name, nil
		})
	}
}

func toString(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}

func newTestEnv(t *testing.T) (*skill.Registry, *Manager, *[]string, *string, *func() (string, error), string) {
	t.Helper()
	r := skill.New()
	var calls []string
	registerFakePrimitives(r, &calls)
	file := filepath.Join(t.TempDir(), "custom_skills.json")
	var pendingLabel string
	var pendingRun func() (string, error)
	m := New(Config{
		File: file,
		Confirm: func(label string, run func() (string, error)) {
			pendingLabel = label
			pendingRun = run
		},
	})
	if err := m.Register(r); err != nil {
		t.Fatalf("Register: %v", err)
	}
	return r, m, &calls, &pendingLabel, &pendingRun, file
}

func createArgs(name string) map[string]any {
	return map[string]any{
		"name":        name,
		"description": "打开哔哩哔哩并搜索指定内容",
		"params":      map[string]any{"query": "搜索关键词"},
		"steps": []any{
			map[string]any{"tool": "open_url", "arguments": map[string]any{"url": "https://www.bilibili.com"}},
			map[string]any{"tool": "search_web", "arguments": map[string]any{"query": "{{query}}"}},
		},
	}
}

func TestCreateConfirmPersistAndRun(t *testing.T) {
	r, _, calls, label, run, file := newTestEnv(t)

	out, err := r.Run(skill.Call{Name: "create_skill", Args: createArgs("bilibili_search")})
	if err != nil {
		t.Fatalf("create_skill: %v", err)
	}
	if !strings.Contains(out, "尚未创建技能 bilibili_search") {
		t.Errorf("create 提示 = %q", out)
	}
	if *label != "创建技能 bilibili_search" {
		t.Errorf("pending label = %q", *label)
	}
	if _, err := os.Stat(file); !os.IsNotExist(err) {
		t.Errorf("确认前不应落盘")
	}
	if _, ok := r.Parse(`{"tool":"bilibili_search","arguments":{"query":"x"}}`); ok {
		t.Errorf("确认前不应注册技能")
	}

	got, err := (*run)()
	if err != nil || got != "已创建技能「bilibili_search」" {
		t.Fatalf("确认创建 = %q, %v", got, err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("确认后应落盘: %v", err)
	}
	if !strings.Contains(r.Prompt(), "bilibili_search") || !strings.Contains(r.Prompt(), "{{query}}") {
		t.Errorf("技能说明未包含新技能: %s", r.Prompt())
	}

	*calls = nil
	out, err = r.Run(skill.Call{Name: "bilibili_search", Args: map[string]any{"query": "怪物猎人"}})
	if err != nil {
		t.Fatalf("run macro: %v", err)
	}
	wantCalls := []string{"open_url:https://www.bilibili.com", "search_web:怪物猎人"}
	if len(*calls) != 2 || (*calls)[0] != wantCalls[0] || (*calls)[1] != wantCalls[1] {
		t.Errorf("calls = %v,期望 %v", *calls, wantCalls)
	}
	if !strings.Contains(out, "怪物猎人") {
		t.Errorf("macro 输出 = %q", out)
	}
	if _, err := r.Run(skill.Call{Name: "bilibili_search", Args: map[string]any{}}); err == nil || !strings.Contains(err.Error(), "缺少参数 query") {
		t.Errorf("缺参数错误 = %v", err)
	}

	// 重新加载持久化文件
	r2 := skill.New()
	var calls2 []string
	registerFakePrimitives(r2, &calls2)
	m2 := New(Config{File: file, Confirm: func(string, func() (string, error)) {}})
	if err := m2.Register(r2); err != nil {
		t.Fatalf("reload Register: %v", err)
	}
	if _, err := r2.Run(skill.Call{Name: "bilibili_search", Args: map[string]any{"query": "x"}}); err != nil {
		t.Fatalf("reload run macro: %v", err)
	}
}

func TestListAndDelete(t *testing.T) {
	r, _, _, label, run, file := newTestEnv(t)
	if out, err := r.Run(skill.Call{Name: "list_skills", Args: map[string]any{}}); err != nil || out != "当前没有自定义技能。" {
		t.Fatalf("list empty = %q, %v", out, err)
	}
	if _, err := r.Run(skill.Call{Name: "create_skill", Args: createArgs("bilibili_search")}); err != nil {
		t.Fatalf("create: %v", err)
	}
	if _, err := (*run)(); err != nil {
		t.Fatalf("confirm create: %v", err)
	}
	if out, err := r.Run(skill.Call{Name: "list_skills", Args: map[string]any{}}); err != nil || !strings.Contains(out, "bilibili_search") {
		t.Fatalf("list = %q, %v", out, err)
	}

	out, err := r.Run(skill.Call{Name: "delete_skill", Args: map[string]any{"name": "bilibili_search"}})
	if err != nil || !strings.Contains(out, "尚未删除技能 bilibili_search") {
		t.Fatalf("delete promt = %q, %v", out, err)
	}
	if *label != "删除技能 bilibili_search" {
		t.Errorf("delete pending label = %q", *label)
	}
	if got, err := (*run)(); err != nil || got != "已删除技能「bilibili_search」" {
		t.Fatalf("confirm delete = %q, %v", got, err)
	}
	if _, ok := r.Parse(`{"tool":"bilibili_search","arguments":{"query":"x"}}`); ok {
		t.Errorf("删除后不应还能解析到技能")
	}
	b, _ := os.ReadFile(file)
	if strings.Contains(string(b), "bilibili_search") {
		t.Errorf("删除后文件仍包含技能: %s", b)
	}
	if out, err := r.Run(skill.Call{Name: "delete_skill", Args: map[string]any{"name": "nope"}}); err != nil || out != "没有找到自定义技能「nope」" {
		t.Fatalf("delete missing = %q, %v", out, err)
	}
}

func TestValidation(t *testing.T) {
	r, _, _, _, _, _ := newTestEnv(t)
	cases := []struct {
		name string
		mod  func(args map[string]any)
		want string
	}{
		{"bad name", func(a map[string]any) { a["name"] = "Bad-Name" }, "不合法"},
		{"builtin", func(a map[string]any) { a["name"] = "open_url" }, "已被内置技能占用"},
		{"close step", func(a map[string]any) {
			a["steps"] = []any{map[string]any{"tool": "close_app", "arguments": map[string]any{"name": "Chrome"}}}
		}, "需要单独语音确认"},
		{"unknown tool", func(a map[string]any) {
			a["steps"] = []any{map[string]any{"tool": "shell", "arguments": map[string]any{"cmd": "id"}}}
		}, "不支持的工具"},
		{"missing step arg", func(a map[string]any) {
			a["steps"] = []any{map[string]any{"tool": "open_url", "arguments": map[string]any{}}}
		}, "缺少 url 参数"},
		{"undeclared param", func(a map[string]any) {
			a["steps"] = []any{map[string]any{"tool": "search_web", "arguments": map[string]any{"query": "{{other}}"}}}
		}, "未声明的参数"},
		{"empty steps", func(a map[string]any) { a["steps"] = []any{} }, "不能为空"},
	}
	for _, c := range cases {
		args := createArgs("test_skill")
		c.mod(args)
		if _, err := r.Run(skill.Call{Name: "create_skill", Args: args}); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: err = %v,期望包含 %q", c.name, err, c.want)
		}
	}
}
