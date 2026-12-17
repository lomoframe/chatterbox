//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"strings"

	"chatterbox/internal/omni"
	"chatterbox/internal/skill"
)

const routeInstruction = `你只做操作意图路由:判断用户这句话是否明确要求立即执行上述某个技能(打开/关闭程序、启动/关闭游戏、退出游戏、打开网址、搜索、点击界面元素等)。
如果是,只输出对应的一行技能调用 JSON;如果只是普通聊天、提问、问怎么做、或表达愿望而不是命令,只输出 {"tool":""}。
注意:“退出游戏/关闭游戏/退出当前游戏/把游戏关了/不玩了退出”等明确要求退出正在运行的游戏时,必须调用 close_game,不要当成普通聊天。
“关闭应用/关闭程序/关闭窗口/关掉这个窗口/退出这个程序”等明确要求关闭当前应用或窗口时,必须调用 close_app,不要当成普通聊天。
用户要求“输入/打字/键入/填写/在输入框里写某段文字”时,必须调用 type_text,不要当成普通聊天;如果用户指明了输入框(如“在搜索框里输入…”),type_text 的 target 填该输入框描述。
用户要求“创建一个技能/新增技能/定义一个新技能/以后我说XX就帮我做YY”时,必须调用 create_skill;要求删除自定义技能时调用 delete_skill;问有哪些自定义技能时调用 list_skills。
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
	if a.ops != nil {
		if runs := a.ops.RunningGames(); len(runs) > 0 {
			names := make([]string, 0, len(runs))
			for _, g := range runs {
				names = append(names, g.Name)
			}
			prompt += "\n当前正在运行的游戏:" + strings.Join(names, "、") + "。用户只说“退出游戏/关闭游戏”时,close_game 的 name 用当前正在运行的游戏名。"
		} else {
			prompt += "\n当前没有正在运行的游戏。"
		}
	}
	if a.ops != nil {
		if fg := a.ops.ForegroundLabel(); fg != "" {
			prompt += "\n当前前台应用/窗口:" + fg + "。用户只说“关闭应用/关闭窗口/关掉这个窗口”时,close_app 的 name 用当前前台应用名,或通用名“应用/窗口”。"
		}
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
