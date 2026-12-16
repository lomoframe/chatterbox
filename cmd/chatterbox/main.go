//go:build linux && (amd64 || arm64)

// Command chatterbox 是话痨的主程序(MVP 语音对话环):
// 麦克风 → 能量门限 VAD → 本地 Paraformer 转写(ASR) → 文本 + 当前画面 PNG
// 对话(qwen4)→ 回复文本 → 本地 MeloTTS → PipeWire 播放。
//
// 典型用法(Steam Frame 上,先装好 helper):
//
//	chatterbox -eye right -flip
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"chatterbox/internal/app"
	"chatterbox/internal/asr"
	"chatterbox/internal/capture"
	"chatterbox/internal/omni"
	"chatterbox/internal/pipe"
	"chatterbox/internal/tts"
	"chatterbox/internal/ui"
)

func main() {
	eye := flag.String("eye", "right", "单眼裁剪:left / right / none")
	flip := flag.Bool("flip", true, "裁剪区旋转 180°(Frame 每眼画面是倒的)")
	maxW := flag.Int("max-width", 1024, "送模型的画面最大宽度")
	noScreen := flag.Bool("no-screen", false, "不取画面(只聊语音)")
	once := flag.Bool("once", false, "处理完第一句语音就退出(验证用)")
	noUI := flag.Bool("no-ui", false, "不开对话显示窗口(默认有 DISPLAY 时开窗口显示 ASR/回复)")

	omniBase := flag.String("omni-base", omni.DefaultBaseURL, "Ollama 地址")
	omniModel := flag.String("omni-model", omni.DefaultModel, "多模态模型(qwen4)")
	omniThink := flag.Bool("omni-think", false, "开启 thinking(慢,默认关)")
	omniMaxTok := flag.Int("omni-max-tokens", 0, "回复 token 上限(num_predict;0 = 用默认 200)")

	asrDef := asr.DefaultConfig()
	asrLib := flag.String("asr-lib", asrDef.LibPath, "ASR 的 onnxruntime 动态库路径")
	asrModelDir := flag.String("asr-model-dir", asrDef.ModelDir, "paraformer_weights 目录")
	asrThreads := flag.Int("asr-threads", 0, "ASR ONNX 线程数(0 = 默认)")

	ttsDef := tts.DefaultConfig()
	ttsLib := flag.String("tts-lib", ttsDef.LibPath, "onnxruntime 动态库路径")
	ttsModelDir := flag.String("tts-model-dir", ttsDef.ModelDir, "melo_weights 目录")
	ttsSpeed := flag.Float64("tts-speed", 1.0, "TTS 语速,1.0 = 正常")
	ttsThreads := flag.Int("tts-threads", 0, "ONNX 线程数(0 = 默认)")

	micTarget := flag.String("mic-target", "", "PipeWire 麦克风目标节点(空 = 默认源)")
	vadThresh := flag.Int("vad-threshold", 0, "VAD 触发门限 RMS(0 = 默认 600)")
	vadHangover := flag.Duration("vad-hangover", 0, "尾音静音多久算一句结束(0 = 默认 600ms)")
	vadMin := flag.Duration("vad-min", 0, "最短语音,更短的当噪声丢弃(0 = 默认 300ms)")
	vadMax := flag.Duration("vad-max", 0, "最长一句(0 = 默认 15s)")
	sysPrompt := flag.String("system", "", "覆盖默认 system prompt(调试用)")
	flag.Parse()

	cfg := app.Config{
		Capture:  capture.Config{MaxWidth: *maxW, Flip180: *flip},
		Eye:      *eye,
		NoScreen: *noScreen,
		ASR: asr.Config{
			LibPath:    *asrLib,
			ModelDir:   *asrModelDir,
			NumThreads: *asrThreads,
		},
		Omni: omni.Config{BaseURL: *omniBase, Model: *omniModel, Think: *omniThink, MaxTokens: *omniMaxTok},
		TTS: tts.Config{
			LibPath:    *ttsLib,
			ModelDir:   *ttsModelDir,
			Speed:      float32(*ttsSpeed),
			NumThreads: *ttsThreads,
		},
		Mic:          pipe.MicConfig{Target: *micTarget, Rate: 16000, Channels: 1},
		VAD:          app.VADConfig{Threshold: *vadThresh, Hangover: *vadHangover, MinSpeech: *vadMin, MaxUtterance: *vadMax},
		SystemPrompt: *sysPrompt,
		Once:         *once,
	}
	// 可选:对话显示窗口(有 DISPLAY 且没被 -no-ui 关掉时开一个窗口)
	var uiWin *ui.Window
	if !*noUI && os.Getenv("DISPLAY") != "" {
		w, err := ui.New("话痨", 960, 640)
		if err != nil {
			fmt.Fprintln(os.Stderr, "chatterbox: 窗口创建失败,继续无窗口运行:", err)
		} else {
			uiWin = w
			cfg.OnText = func(kind, text string) { uiWin.Append(kind, text) }
		}
	}

	a, err := app.New(cfg)
	if err != nil {
		if uiWin != nil {
			uiWin.Destroy()
		}
		fmt.Fprintln(os.Stderr, "chatterbox:", err)
		os.Exit(1)
	}
	defer a.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if uiWin == nil {
		if err := a.Run(ctx); err != nil {
			fmt.Fprintln(os.Stderr, "chatterbox:", err)
			os.Exit(1)
		}
		return
	}
	defer uiWin.Destroy()
	uiWin.Append("info", "话痨已就绪,等待语音…(按 Esc 或关闭窗口退出)")
	runDone := make(chan struct{})
	var appErr error
	go func() {
		appErr = a.Run(ctx)
		close(runDone)
		uiWin.Quit()
	}()
	_ = uiWin.Run() // 主线程:窗口事件循环
	stop()
	<-runDone
	if appErr != nil {
		fmt.Fprintln(os.Stderr, "chatterbox:", appErr)
		os.Exit(1)
	}
}
