//go:build linux && (amd64 || arm64)

package app

import "testing"

func TestFilterEcho(t *testing.T) {
	cases := []struct {
		name       string
		heard      string
		reply      string
		want       string
		wantEchoed bool
	}{
		{"正常回复", "你觉得这款游戏怎么样？", "这游戏超好玩,16%进度141小时!", "这游戏超好玩,16%进度141小时!", false},
		{"纯复读", "不是吧这个我都打完了呀", "不是吧这个我都打完了呀", "", true},
		{"纯复读带标点", "哎，你怎么总是重复我说话？", "哎,你怎么总是重复我说话?", "", true},
		{"原话+回答", "你觉得这款游戏怎么样？", "你觉得这款游戏怎么样？  \nMinecraft Dungeons超好玩!", "Minecraft Dungeons超好玩!", true},
		{"原话+回答(短)", "还有呢", "还有呢？刚看到Minecraft的进度。", "刚看到Minecraft的进度。", true},
		{"正常复述式开头(去掉后没内容)", "还有呢", "还有呢？", "", true},
		{"短问候不算复读", "你好", "你好呀！今天天气不错。", "你好呀！今天天气不错。", false},
		{"近似问候不算", "你好啊，小花。", "你好呀小花！今天看回顾好酷。", "你好呀小花！今天看回顾好酷。", false},
		{"空heard", "", "随便说说", "随便说说", false},
		{"复读后只剩一个字", "还有呢", "还有呢，嗯", "", true},
	}
	for _, c := range cases {
		got, echoed := filterEcho(c.heard, c.reply)
		if got != c.want || echoed != c.wantEchoed {
			t.Errorf("%s: filterEcho(%q,%q) = (%q,%v),期望 (%q,%v)",
				c.name, c.heard, c.reply, got, echoed, c.want, c.wantEchoed)
		}
	}
}

func TestIsASRPromptEcho(t *testing.T) {
	if !isASRPromptEcho("只转写这段音频里的文字,不要解释,不要回答。") {
		t.Error("应识别为复读了 ASR 提示词")
	}
	if isASRPromptEcho("你觉得这款游戏怎么样") {
		t.Error("正常转写被误判")
	}
}
