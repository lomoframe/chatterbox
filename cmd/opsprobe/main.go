//go:build linux && (amd64 || arm64)

// Command opsprobe 验证 internal/ops 的操作类技能(打开/关闭程序、启动/关闭游戏、
// Chrome 打开网址/搜索)。关闭类操作默认只显示待确认提示,加 -yes 才真正执行。
//
//	opsprobe -list
//	opsprobe -do open-app -arg Chrome
//	opsprobe -do close-app -arg Chrome -yes
//	opsprobe -do open-url -arg https://example.com
//	opsprobe -do search -arg "怪物猎人 攻略"
package main

import (
	"flag"
	"fmt"
	"os"

	"chatterbox/internal/input"
	"chatterbox/internal/ops"
	"chatterbox/internal/skill"
)

func main() {
	list := flag.Bool("list", false, "打印已发现的程序/游戏与技能说明")
	do := flag.String("do", "", "open-app|close-app|open-game|close-game|open-url|search")
	arg := flag.String("arg", "", "操作目标(程序名/游戏名/网址/关键词)")
	yes := flag.Bool("yes", false, "关闭类操作直接确认执行")
	flag.Parse()

	o := ops.New(ops.Config{
		ForegroundWindow: func() (ops.Foreground, error) {
			w, err := input.ActiveWindow()
			if err != nil {
				return ops.Foreground{}, err
			}
			return ops.Foreground{ID: w.ID, PID: w.PID, Title: w.Title, Class: w.Class}, nil
		},
		CloseWindow:  func(id uint64) error { return input.CloseWindow(id) },
		WindowExists: func(id uint64) bool { return input.WindowExists(id) },
	})
	r := skill.New()
	if err := o.Register(r); err != nil {
		fatal(err)
	}
	if *list {
		fmt.Println(r.Prompt())
		return
	}
	calls := map[string]struct {
		skill string
		key   string
	}{
		"open-app":   {"open_app", "name"},
		"close-app":  {"close_app", "name"},
		"open-game":  {"open_game", "name"},
		"close-game": {"close_game", "name"},
		"open-url":   {"open_url", "url"},
		"search":     {"search_web", "query"},
	}
	c, ok := calls[*do]
	if !ok || *arg == "" {
		fmt.Fprintln(os.Stderr, "opsprobe: 需要 -do <动作> -arg <目标>;动作见源码或 -list")
		os.Exit(2)
	}
	out, err := r.Run(skill.Call{Name: c.skill, Args: map[string]any{c.key: *arg}})
	if err != nil {
		fatal(err)
	}
	fmt.Println(out)
	if o.PendingLabel() != "" {
		fmt.Println("待确认:", o.PendingLabel())
		if *yes {
			out, err = o.ConfirmPending()
			if err != nil {
				fatal(err)
			}
			fmt.Println(out)
		}
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "opsprobe:", err)
	os.Exit(1)
}
