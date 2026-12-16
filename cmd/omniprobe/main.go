// Command omniprobe 给内网 Qwen3-Omni(Ollama)发一条消息(可带一张图)并打印回复与耗时。
//
//	omniprobe -img bin/eye-right-flip.png "画面里是什么界面?"
//	omniprobe -think "长篇思考一个问题……"
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"chatterbox/internal/omni"
)

func main() {
	base := flag.String("base", "", "Ollama 地址(默认 "+omni.DefaultBaseURL+")")
	model := flag.String("model", "", "模型名(默认 "+omni.DefaultModel+")")
	think := flag.Bool("think", false, "开启 thinking(实测关≈2.4s,开≈30s)")
	img := flag.String("img", "", "附带的一张图片路径(PNG/JPEG)")
	flag.Parse()

	prompt := strings.Join(flag.Args(), " ")
	if prompt == "" {
		fmt.Fprintln(os.Stderr, "omniprobe: 需要一个提问(位置参数)")
		os.Exit(2)
	}
	msgs := []omni.Message{{Role: "user", Text: prompt}}
	if *img != "" {
		b, err := os.ReadFile(*img)
		if err != nil {
			fatal(err)
		}
		msgs[0].Images = [][]byte{b}
	}
	c := omni.New(omni.Config{BaseURL: *base, Model: *model, Think: *think})
	t0 := time.Now()
	rep, err := c.Chat(context.Background(), msgs)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("耗时 %.2fs(模型 %s,think=%v)\n", time.Since(t0).Seconds(), c.Model(), *think)
	fmt.Printf("Ollama 统计: total=%s load=%s prompt=%d tokens/%s eval=%d tokens/%s\n",
		rep.Stats.Total, rep.Stats.Load, rep.Stats.PromptCount, rep.Stats.PromptEval,
		rep.Stats.EvalCount, rep.Stats.Eval)
	if rep.Thinking != "" {
		fmt.Println("--- thinking ---")
		fmt.Println(rep.Thinking)
	}
	fmt.Println("--- 回复 ---")
	fmt.Println(rep.Text)
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "omniprobe:", err)
	os.Exit(1)
}
