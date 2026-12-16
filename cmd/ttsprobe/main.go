// Command ttsprobe 验证 internal/tts(本地 MeloTTS,Go + ONNX):合成文本为 PCM,
// 可存 WAV、可选经 internal/pipe 播放。
//
//	ttsprobe "你好,我是话痨。"
//	ttsprobe -play -out /tmp/tts.wav "你好,我是话痨。"
package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"chatterbox/internal/pipe"
	"chatterbox/internal/tts"
)

func main() {
	def := tts.DefaultConfig()
	lib := flag.String("lib", def.LibPath, "onnxruntime 动态库路径")
	modelDir := flag.String("model-dir", def.ModelDir, "melo_weights 目录")
	speed := flag.Float64("speed", 1.0, "语速,1.0 = 正常")
	threads := flag.Int("threads", 0, "ONNX 线程数(0 = 默认)")
	out := flag.String("out", "", "把合成的 WAV 写到该文件")
	play := flag.Bool("play", false, "用系统默认输出播放合成的语音")
	flag.Parse()

	text := strings.Join(flag.Args(), " ")
	if text == "" {
		fmt.Fprintln(os.Stderr, "ttsprobe: 需要要合成的文本(位置参数)")
		os.Exit(2)
	}
	cfg := tts.Config{
		LibPath:    *lib,
		ModelDir:   *modelDir,
		Speed:      float32(*speed),
		NumThreads: *threads,
	}

	t0 := time.Now()
	e, err := tts.New(cfg)
	if err != nil {
		fatal(err)
	}
	defer e.Destroy()
	fmt.Printf("引擎就绪(加载模型 %.2fs)\n", time.Since(t0).Seconds())

	t1 := time.Now()
	pcm, err := e.Synthesize(text)
	if err != nil {
		fatal(err)
	}
	dt := time.Since(t1)
	secs := float64(len(pcm)) / 2 / float64(tts.SampleRate)
	fmt.Printf("合成 %d 字节(%.2f 秒 @%dHz),耗时 %s(RTF %.2f)\n",
		len(pcm), secs, tts.SampleRate, dt.Round(time.Millisecond), dt.Seconds()/secs)

	if *out != "" {
		wav := tts.EncodeWAV(pcm, tts.SampleRate)
		if err := os.WriteFile(*out, wav, 0o644); err != nil {
			fatal(err)
		}
		fmt.Println("已写出", *out)
	}
	if *play {
		pl, err := pipe.OpenPlayer(pipe.PlayerConfig{Rate: tts.SampleRate, Channels: 1})
		if err != nil {
			fatal(err)
		}
		defer pl.Close()
		if _, err := pl.Write(pcm); err != nil {
			fatal(err)
		}
		if err := pl.Drain(); err != nil {
			fatal(err)
		}
		fmt.Println("播放完成")
	}
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "ttsprobe:", err)
	os.Exit(1)
}
