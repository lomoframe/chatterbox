package skill

import (
	"strings"
	"testing"
)

func TestRegisterPromptParseRun(t *testing.T) {
	r := New()
	gotLang := ""
	err := r.Register(Def{
		Name:        "set_language",
		Description: "切换回复语言",
		Params:      `{"language":"zh|en"}`,
		Run: func(args map[string]any) (string, error) {
			gotLang, _ = args["language"].(string)
			return "已切换为 " + gotLang, nil
		},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}

	p := r.Prompt()
	for _, want := range []string{"set_language", "切换回复语言", `"tool":"<技能名>"`, `"language"`} {
		if !strings.Contains(p, want) {
			t.Errorf("Prompt 缺少 %q:\n%s", want, p)
		}
	}

	cases := []struct {
		text string
		ok   bool
		lang string
	}{
		{`{"tool":"set_language","arguments":{"language":"en"}}`, true, "en"},
		{"```json\n{\"tool\": \"set_language\", \"arguments\": {\"language\": \"zh\"}}\n```", true, "zh"},
		{`{"name":"set_language","arguments":{}}`, true, ""},
		{`The user wants to switch.{"tool":"set_language","arguments":{"language":"zh"}}`, true, "zh"},
		{`{"tool":"unknown","arguments":{}}`, false, ""},
		{`今天天气不错`, false, ""},
		{`不是 JSON {也不是工具调用}`, false, ""},
	}
	for _, c := range cases {
		call, ok := r.Parse(c.text)
		if ok != c.ok {
			t.Errorf("Parse(%q) ok=%v,期望 %v", c.text, ok, c.ok)
			continue
		}
		if !ok {
			continue
		}
		out, err := r.Run(call)
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if gotLang != c.lang {
			t.Errorf("Parse(%q) lang=%q,期望 %q", c.text, gotLang, c.lang)
		}
		if !strings.Contains(out, "已切换为") {
			t.Errorf("Run 返回 %q", out)
		}
	}

	if _, err := r.Run(Call{Name: "nope"}); err == nil {
		t.Error("未知技能应报错")
	}
	if err := r.Register(Def{Name: ""}); err == nil {
		t.Error("空名注册应报错")
	}
	if p := New().Prompt(); p != "" {
		t.Errorf("空注册表 Prompt = %q,期望空", p)
	}
}
