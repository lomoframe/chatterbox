//go:build linux && (amd64 || arm64)

package app

import (
	"strings"
	"testing"
)

func TestSplitSentences(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want []string
	}{
		{"基本三句", "你好。今天天气不错!想玩什么?", []string{"你好。", "今天天气不错!", "想玩什么?"}},
		{"换行也切", "第一句\n第二句", []string{"第一句", "第二句"}},
		{"英文句点跟空白", "Hi. Bye.", []string{"Hi.", "Bye."}},
		{"小数点不切", "圆周率 3.14 左右。", []string{"圆周率 3.14 左右。"}},
		{"空串", "   ", nil},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			got := splitSentences(tt.in)
			if strings.Join(got, "|") != strings.Join(tt.want, "|") {
				t.Errorf("splitSentences(%q) = %q,期望 %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestSplitSentencesLongComma(t *testing.T) {
	// 多从句的长句应在逗号处被切开;拼回去应等于原文
	in := "这是一个很长的句子," + strings.Repeat("有很多很多内容,", 10) + "最后结束。"
	got := splitSentences(in)
	if len(got) < 3 {
		t.Fatalf("长句没有在逗号处切开: %q", got)
	}
	for _, s := range got {
		if n := len([]rune(s)); n > 96 {
			t.Errorf("片段过长(%d runes): %q", n, s)
		}
	}
	if strings.Join(got, "") != in {
		t.Errorf("切分后拼不回原文:\n got %q\n  in %q", strings.Join(got, ""), in)
	}
}
