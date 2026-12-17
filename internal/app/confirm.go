//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"fmt"
	"strings"

	"chatterbox/internal/omni"
	"chatterbox/internal/ops"
)

const confirmJudgePrompt = `你是语音助手的意图判断器。助手刚刚向用户确认是否执行一个关闭操作。
请只根据用户回答判断意图,只输出一个英文词,不要解释、不要标点:
confirm = 用户同意执行关闭
cancel = 用户拒绝或取消关闭
other = 其它情况(包括用户拒绝的同时提出新请求,或内容与确认无关)`

// judgeConfirmation 让对话模型判断用户对关闭确认问题的回答。
func (a *App) judgeConfirmation(ctx context.Context, label, heard string) (ops.ConfirmResult, error) {
	if a.omni == nil {
		return ops.ConfirmUnknown, fmt.Errorf("模型客户端未初始化")
	}
	userText := fmt.Sprintf("待确认操作:%s\n助手刚才问:确定要%s吗?\n用户回答:%s", label, label, heard)
	rep, err := a.omni.Chat(ctx, []omni.Message{
		{Role: "system", Text: confirmJudgePrompt},
		{Role: "user", Text: userText},
	})
	if err != nil {
		return ops.ConfirmUnknown, err
	}
	return parseConfirmJudgement(rep.Text), nil
}

// parseConfirmJudgement 解析模型输出的 confirm/cancel/other。
func parseConfirmJudgement(text string) ops.ConfirmResult {
	s := strings.ToLower(strings.TrimSpace(text))
	s = strings.Trim(s, " \t\r\n.。!！?？\"'`*")
	switch {
	case strings.HasPrefix(s, "confirm"), strings.HasPrefix(s, "确认"), strings.HasPrefix(s, "同意"):
		return ops.ConfirmYes
	case strings.HasPrefix(s, "cancel"), strings.HasPrefix(s, "取消"), strings.HasPrefix(s, "拒绝"):
		return ops.ConfirmNo
	case strings.HasPrefix(s, "other"), strings.HasPrefix(s, "其他"), strings.HasPrefix(s, "其它"):
		return ops.ConfirmUnknown
	}
	// 兜底:模型若多说了解释,取最早出现的判断词
	best := -1
	res := ops.ConfirmUnknown
	for _, p := range []struct {
		word string
		res  ops.ConfirmResult
	}{
		{"confirm", ops.ConfirmYes},
		{"cancel", ops.ConfirmNo},
		{"other", ops.ConfirmUnknown},
	} {
		if i := strings.Index(s, p.word); i >= 0 && (best < 0 || i < best) {
			best, res = i, p.res
		}
	}
	return res
}
