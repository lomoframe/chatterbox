//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"strings"

	"chatterbox/internal/omni"
	"chatterbox/internal/skill"
)

const routeInstruction = `你只做操作意图路由:判断用户这句话是否明确要求立即执行上述某个技能(打开/关闭程序、启动/关闭游戏、打开网址、搜索、点击界面元素等)。
如果是,只输出对应的一行技能调用 JSON;如果只是普通聊天、提问、问怎么做、或表达愿望而不是命令,只输出 {"tool":""}。
不要解释,不要复述用户的话。`

// routeOperation 用模型判断用户是否明确要求执行操作类技能,返回技能调用与模型原始 JSON。
func (a *App) routeOperation(ctx context.Context, heard string) (skill.Call, string, bool) {
	if a.ops == nil {
		return skill.Call{}, "", false
	}
	rc := a.router
	if rc == nil {
		rc = a.omni
	}
	if rc == nil {
		return skill.Call{}, "", false
	}
	prompt := a.skills.Prompt()
	if prompt == "" {
		return skill.Call{}, "", false
	}
	prompt += "\n" + routeInstruction
	rep, err := rc.Chat(ctx, []omni.Message{
		{Role: "system", Text: prompt},
		{Role: "user", Text: "用户说:" + heard},
	})
	if err != nil {
		a.log.Printf("操作路由判断失败: %v", err)
		return skill.Call{}, "", false
	}
	raw := strings.TrimSpace(rep.Text)
	call, ok := a.skills.Parse(raw)
	if !ok {
		return skill.Call{}, "", false
	}
	return call, raw, true
}
