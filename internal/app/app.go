//go:build linux && (amd64 || arm64)

// Package app 是话痨的主对话环(MVP):
// 麦克风 → 能量门限 VAD 断句 → 本地 Paraformer 转写语音(ASR)→
// 文本 + 当前画面 PNG 问内网多模态模型(qwen4)→ 回复文本 →
// 本地 MeloTTS 合成 → PipeWire 播放。
package app

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"image"
	"image/png"
	"io"
	"log"
	"os"
	"strings"
	"time"

	"chatterbox/internal/asr"
	"chatterbox/internal/capture"
	"chatterbox/internal/dynskill"
	"chatterbox/internal/input"
	"chatterbox/internal/omni"
	"chatterbox/internal/ops"
	"chatterbox/internal/pipe"
	"chatterbox/internal/skill"
	"chatterbox/internal/steamui"
	"chatterbox/internal/tts"
)

const (
	micRate    = 16000 // 麦克风/ASR 用 16k 单声道 S16LE
	maxHistory = 6     // 保留最近多少条文本回合(3 轮)
)

const defaultSystemPrompt = `你是「话痨」,一个陪伴用户的 VR AI 伙伴。用户会通过语音向你提问或聊天,同时会附上用户当前看到的画面截图。请结合画面,用当前回复语言口语化地回答:默认简短,一般 1~2 句、40 字左右;用户要求详细说明或问题确实需要时可以适当展开,但不要啰嗦。不要用 markdown、列表、表情符号。不要复述用户的原话,直接回答问题。回答会被直接朗读出来。`

// Config 是主对话环的配置(各子项 0 值使用各自默认)。
type Config struct {
	Capture  capture.Config
	Eye      string // 单眼裁剪:left / right / none;空 = right
	NoScreen bool   // 不取画面(没有显示/helper 的开发场景)

	ASR    asr.Config
	Omni   omni.Config
	TTS    tts.Config
	Mic    pipe.MicConfig
	Player pipe.PlayerConfig
	VAD    VADConfig

	SystemPrompt     string // 覆盖默认 system prompt
	CustomSkillsFile string // 自定义组合技能持久化文件;空 = 默认位置
	Once             bool   // 处理完第一句语音就退出(验证用)
	// OnText 在对话进展时被调用(kind:"heard" 识别结果 / "reply" 回复),供 UI 显示。
	OnText func(kind, text string)
}

// App 是主对话环实例。
type App struct {
	cfg     Config
	cap     *capture.Capturer
	asr     *asr.Engine
	tts     *tts.Engine
	omni    *omni.Client
	router  *omni.Client
	locator *omni.Client
	vad     *VAD
	log     *log.Logger
	mic     *pipe.Mic
	play    *pipe.Player
	history []omni.Message
	system  string

	skills     *skill.Registry
	ops        *ops.Ops
	steamUI    *steamui.Client
	outputLang string // 当前回复语言代码(默认 zh)

	lastShotPNG          []byte // 本轮 VR 眼图(给 click 兜底定位用)
	lastShotW, lastShotH int
}

// New 构造 App:加载 TTS 模型、初始化 omni 客户端与取画面(可选)。
func New(cfg Config) (*App, error) {
	if cfg.Eye == "" {
		cfg.Eye = "right"
	}
	if cfg.Mic.Rate == 0 {
		cfg.Mic.Rate = micRate
	}
	if cfg.Mic.Channels == 0 {
		cfg.Mic.Channels = 1
	}
	if cfg.Player.Rate == 0 {
		cfg.Player.Rate = tts.SampleRate
	}
	if cfg.Player.Channels == 0 {
		cfg.Player.Channels = 1
	}
	if cfg.TTS.LibPath == "" || cfg.TTS.ModelDir == "" {
		def := tts.DefaultConfig()
		if cfg.TTS.LibPath == "" {
			cfg.TTS.LibPath = def.LibPath
		}
		if cfg.TTS.ModelDir == "" {
			cfg.TTS.ModelDir = def.ModelDir
		}
	}
	if cfg.TTS.Speed <= 0 {
		cfg.TTS.Speed = 1.0
	}
	if cfg.ASR.LibPath == "" || cfg.ASR.ModelDir == "" {
		def := asr.DefaultConfig()
		if cfg.ASR.LibPath == "" {
			cfg.ASR.LibPath = def.LibPath
		}
		if cfg.ASR.ModelDir == "" {
			cfg.ASR.ModelDir = def.ModelDir
		}
	}
	if cfg.Omni.MaxTokens == 0 {
		cfg.Omni.MaxTokens = 300 // 给较长回复留空间,同时避免跑飞太长拖慢语音播报
	}
	system := cfg.SystemPrompt
	if system == "" {
		system = defaultSystemPrompt
	}

	routerCfg := cfg.Omni
	routerCfg.Think = false
	routerCfg.MaxTokens = 80
	routerCfg.Format = "json"
	routerCfg.Options = map[string]any{"temperature": 0.0}

	locatorCfg := cfg.Omni
	locatorCfg.Think = false
	locatorCfg.MaxTokens = 120
	locatorCfg.Format = "json"
	locatorCfg.Options = map[string]any{"temperature": 0.0}

	opsCfg := ops.Config{
		ForegroundWindow: func() (ops.Foreground, error) {
			w, err := input.ActiveWindow()
			if err != nil {
				return ops.Foreground{}, err
			}
			return ops.Foreground{ID: w.ID, PID: w.PID, Title: w.Title, Class: w.Class}, nil
		},
		CloseWindow:  func(id uint64) error { return input.CloseWindow(id) },
		WindowExists: func(id uint64) bool { return input.WindowExists(id) },
	}
	a := &App{
		cfg:        cfg,
		omni:       omni.New(cfg.Omni),
		router:     omni.New(routerCfg),
		locator:    omni.New(locatorCfg),
		vad:        NewVAD(cfg.VAD, micRate),
		log:        log.New(os.Stderr, "chatterbox ", log.Ltime|log.Lmsgprefix),
		system:     system,
		outputLang: "zh",
		skills:     skill.New(),
		ops:        ops.New(opsCfg),
		steamUI:    steamui.New(steamui.Config{}),
	}
	// 内置技能:切换回复语言(默认简体中文)。模型按需通过 JSON 协议调用。
	if err := a.skills.Register(skill.Def{
		Name:        "set_language",
		Description: "切换回复使用的输出语言。用户要求换一种语言回答、或指定用某种语言交流时调用。",
		Params:      `{"language": "<语言代码: zh=简体中文, en=英文, ja=日文, ko=韩文>"}`,
		Run: func(args map[string]any) (string, error) {
			lang := strings.ToLower(strings.TrimSpace(fmt.Sprint(args["language"])))
			if lang == "" || lang == "<nil>" {
				return "", fmt.Errorf("缺少 language 参数")
			}
			a.outputLang = lang
			return "已把回复语言切换为" + langName(lang), nil
		},
	}); err != nil {
		return nil, err
	}
	// 操作类技能:打开/关闭程序、启动/关闭 Steam 游戏、Chrome 打开网址/搜索。
	if err := a.ops.Register(a.skills); err != nil {
		return nil, err
	}
	// 通用界面点击:截图 → 视觉定位 → 鼠标点击。
	if err := a.registerClickSkill(); err != nil {
		return nil, err
	}
	// 文本输入:替代键盘打字(SteamVR CDP 或 X11 XTest)。
	if err := a.registerTypeTextSkill(); err != nil {
		return nil, err
	}
	// 动态组合技能:模型可创建/删除自定义宏技能(确认后持久化)。
	dyn := dynskill.New(dynskill.Config{
		File: cfg.CustomSkillsFile,
		Confirm: func(label string, run func() (string, error)) {
			a.ops.SetPending(label, run)
		},
	})
	if err := dyn.Register(a.skills); err != nil {
		return nil, err
	}
	var err error
	a.tts, err = tts.New(cfg.TTS)
	if err != nil {
		return nil, err
	}
	a.asr, err = asr.New(cfg.ASR)
	if err != nil {
		a.tts.Destroy()
		return nil, err
	}
	if !cfg.NoScreen {
		capn, err := capture.New(cfg.Capture)
		if err != nil {
			a.tts.Destroy()
			a.asr.Destroy()
			return nil, err
		}
		s := capn.Scanout()
		switch cfg.Eye {
		case "left":
			capn.SetCrop(image.Rect(0, 0, s.Width/2, s.Height))
		case "right":
			capn.SetCrop(image.Rect(s.Width/2, 0, s.Width, s.Height))
		case "none":
			capn.SetCrop(image.Rectangle{})
		default:
			_ = capn.Close()
			a.tts.Destroy()
			a.asr.Destroy()
			return nil, fmt.Errorf("未知 Eye %q(可选 left/right/none)", cfg.Eye)
		}
		a.cap = capn
	}
	return a, nil
}

// langName 把语言代码转成给模型看的名称。
func langName(code string) string {
	switch code {
	case "zh", "zh-cn", "chinese", "中文":
		return "简体中文"
	case "en", "english", "英文":
		return "英文(English)"
	case "ja", "japanese", "日文":
		return "日文"
	case "ko", "korean", "韩文":
		return "韩文"
	}
	return code
}

// systemText 生成本轮 system prompt:基础设定 + 当前回复语言 + 可用技能说明。
func (a *App) systemText() string {
	var b strings.Builder
	b.WriteString(a.system)
	b.WriteString("\n当前回复语言:")
	b.WriteString(langName(a.outputLang))
	if a.ops != nil {
		if runs := a.ops.RunningGames(); len(runs) > 0 {
			names := make([]string, 0, len(runs))
			for _, g := range runs {
				names = append(names, g.Name)
			}
			b.WriteString("\n当前正在运行的游戏:")
			b.WriteString(strings.Join(names, "、"))
			b.WriteString("(用户明确要求退出游戏时必须调用 close_game,不要只口头答应)")
		}
		if fg := a.ops.ForegroundLabel(); fg != "" {
			b.WriteString("\n当前前台应用/窗口:")
			b.WriteString(fg)
			b.WriteString("(用户明确要求关闭应用/窗口时必须调用 close_app,不要只口头答应)")
		}
	}
	if p := a.skills.Prompt(); p != "" {
		b.WriteString("\n\n")
		b.WriteString(p)
	}
	return b.String()
}

// Close 释放 App 持有的资源(New 之后、Run 结束调用)。
func (a *App) Close() {
	if a.cap != nil {
		_ = a.cap.Close()
		a.cap = nil
	}
	if a.asr != nil {
		a.asr.Destroy()
		a.asr = nil
	}
	if a.tts != nil {
		a.tts.Destroy()
		a.tts = nil
	}
}

// Run 跑主对话环,直到 ctx 取消(或 Once 处理完第一句就返回)。
func (a *App) Run(ctx context.Context) error {
	mic, err := pipe.OpenMic(a.cfg.Mic)
	if err != nil {
		return err
	}
	defer mic.Close()
	play, err := pipe.OpenPlayer(a.cfg.Player)
	if err != nil {
		return err
	}
	defer play.Close()
	a.mic = mic
	a.play = play

	a.log.Printf("就绪:麦克风 %dHz/%dch,VAD 门限 %d(挂起 %v);%s",
		mic.Rate(), mic.Channels(), a.vad.cfg.Threshold, a.vad.cfg.Hangover, a.screenDesc())

	buf := make([]byte, 4096)
	for {
		if ctx.Err() != nil {
			return nil
		}
		n, err := mic.ReadTimeout(buf, 300*time.Millisecond)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return fmt.Errorf("读麦克风: %w", err)
		}
		if n == 0 {
			continue
		}
		for _, utt := range a.vad.Process(buf[:n]) {
			if ctx.Err() != nil {
				return nil
			}
			a.log.Printf("语音 %.2f 秒,开始处理", float64(len(utt))/2/micRate)
			herr := a.handleUtterance(ctx, utt)
			if herr != nil {
				a.log.Printf("处理失败: %v", herr)
			}
			a.drainMic()
			if a.cfg.Once {
				return herr
			}
		}
	}
}

func (a *App) screenDesc() string {
	if a.cap == nil {
		return "不取画面"
	}
	s := a.cap.Scanout()
	return fmt.Sprintf("取画面 %dx%d(%s 眼)", s.Width, s.Height, a.cfg.Eye)
}

// emit 把对话进展通知给外部(若设置了 OnText)。
func (a *App) emit(kind, text string) {
	if a.cfg.OnText != nil {
		a.cfg.OnText(kind, text)
	}
}

// drainMic 丢弃处理/播放期间积压的麦克风数据并重置 VAD(避免回声/旧声音再触发)。
func (a *App) drainMic() {
	buf := make([]byte, 8192)
	for {
		n, err := a.mic.ReadTimeout(buf, 0)
		if err != nil || n == 0 {
			break
		}
	}
	a.vad.Reset()
}

// handlePending 处理上一轮挂起的关闭确认:由对话模型判断用户是确认、取消
// 还是其它意图;确认则执行,取消则放弃,其它则取消并继续正常对话。
func (a *App) handlePending(ctx context.Context, heard string) (string, bool) {
	if a.ops == nil {
		return "", false
	}
	label := a.ops.PendingLabel()
	if label == "" {
		return "", false
	}
	res, err := a.judgeConfirmation(ctx, label, heard)
	if err != nil {
		a.log.Printf("判断确认意图失败: %v;取消 %s", err, label)
		a.ops.CancelPending()
		return "", false
	}
	switch res {
	case ops.ConfirmYes:
		out, err := a.ops.ConfirmPending()
		if err != nil {
			a.log.Printf("确认执行 %s 失败: %v", label, err)
			return "抱歉," + label + "失败:" + err.Error(), true
		}
		a.log.Printf("确认执行 %s: %s", label, out)
		return out, true
	case ops.ConfirmNo:
		a.ops.CancelPending()
		a.log.Printf("取消 %s", label)
		return "好的,已取消" + label + "。", true
	default:
		a.ops.CancelPending()
		a.log.Printf("用户未确认,%s 已取消", label)
		return "", false
	}
}

// handleUtterance 处理一句完整语音:ASR ∥ 抓画面 → 对话 → 分句流式 TTS+播放。
func (a *App) handleUtterance(ctx context.Context, pcm16k []byte) error {
	tStart := time.Now()
	a.lastShotPNG = nil

	// 0) 并行:一边 ASR 一边抓当前画面(PNG)
	type grabResult struct {
		png  []byte
		w, h int
		took time.Duration
		err  error
	}
	grabCh := make(chan grabResult, 1)
	if a.cap != nil {
		go func() {
			t := time.Now()
			fr, err := a.cap.Grab()
			if err != nil {
				grabCh <- grabResult{err: err}
				return
			}
			pngBytes, err := encodePNG(fr)
			grabCh <- grabResult{png: pngBytes, w: fr.Width, h: fr.Height, took: time.Since(t), err: err}
		}()
	}

	// 1) 语音 → 文本(本地 Paraformer,输入 16k S16LE 整句)
	t0 := time.Now()
	heard, err := a.asr.Transcribe(pcm16k)
	if err != nil {
		if a.cap != nil {
			<-grabCh
		}
		return fmt.Errorf("ASR: %w", err)
	}
	heard = strings.TrimSpace(heard)
	if heard == "" {
		if a.cap != nil {
			<-grabCh
		}
		a.log.Printf("ASR 没听到内容(%s),跳过", time.Since(t0).Round(time.Millisecond))
		return nil
	}
	a.log.Printf("听到(%s):%s", time.Since(t0).Round(time.Millisecond), heard)
	a.emit("heard", heard)

	// 2) 收画面结果(ASR 期间已在后台抓完)
	var imgPNG []byte
	if a.cap != nil {
		gr := <-grabCh
		if gr.err != nil {
			a.log.Printf("取画面/编码失败(本次无图继续): %v", gr.err)
		} else {
			imgPNG = gr.png
			a.lastShotPNG = imgPNG
			a.lastShotW, a.lastShotH = gr.w, gr.h
			a.log.Printf("画面 %dx%d → PNG %d 字节(%s,与 ASR 并行)",
				gr.w, gr.h, len(imgPNG), gr.took.Round(time.Millisecond))
		}
	}

	// 3) 对话:先处理上一轮关闭操作的语音确认;否则走
	//    system + 历史 + 本轮(用户文本 + 画面图)
	//    - 模型输出技能调用(JSON)时执行技能,把结果回给模型继续生成最终回复
	//    - 模型偶发会复述用户原话(纯复读或“原话+回答”),纯复读时换更严提示重试一次
	var reply string
	if r, done := a.handlePending(ctx, heard); done {
		reply = r
		a.log.Printf("确认回复:%s", reply)
	} else {
		t1 := time.Now()
		// 先让模型做一次意图路由:明确的操作请求先执行技能,再让主模型根据结果回复。
		preCall, preRaw, preOK := a.routeOperation(ctx, heard)
		var preOut string
		if preOK {
			out, serr := a.skills.Run(preCall)
			if serr != nil {
				out = "执行失败:" + serr.Error()
			}
			preOut = out
			a.log.Printf("路由技能 %s(%v): %s", preCall.Name, preCall.Args, out)
		}
		user := omni.Message{Role: "user", Text: heard}
		if imgPNG != nil {
			user.Images = [][]byte{imgPNG}
		}
		echoTries := 0
		msgs := make([]omni.Message, 0, 5+len(a.history))
		msgs = append(msgs, omni.Message{Role: "system", Text: a.systemText()})
		msgs = append(msgs, a.history...)
		msgs = append(msgs, user)
		if preOK {
			msgs = append(msgs,
				omni.Message{Role: "assistant", Text: preRaw},
				omni.Message{Role: "user", Text: "（技能 " + preCall.Name + " 执行结果:" + preOut + "）继续回答用户刚才的问题,不要提技能/工具/JSON。"},
			)
		}
		for step := 0; step < 5; step++ {
			rep, err := a.omni.Chat(ctx, msgs)
			if err != nil {
				return fmt.Errorf("对话: %w", err)
			}
			raw := strings.TrimSpace(rep.Text)
			if call, ok := a.skills.Parse(raw); ok {
				out, serr := a.skills.Run(call)
				if serr != nil {
					out = "执行失败:" + serr.Error()
				}
				a.log.Printf("技能 %s(%v): %s", call.Name, call.Args, out)
				msgs[0] = omni.Message{Role: "system", Text: a.systemText()}
				msgs = append(msgs,
					omni.Message{Role: "assistant", Text: raw},
					omni.Message{Role: "user", Text: "（技能 " + call.Name + " 执行结果:" + out + "）继续回答用户刚才的问题,不要提技能/工具/JSON。"},
				)
				continue
			}
			clean, echoed := filterEcho(heard, raw)
			if echoed {
				a.log.Printf("回复复读了用户的话(第 %d 次):%q", echoTries+1, raw)
				echoTries++
				if clean == "" && echoTries < 2 {
					msgs[0] = omni.Message{Role: "system", Text: a.systemText() + "\n重要:不要复述用户的原话,直接回答用户的问题。"}
					continue
				}
				reply = clean
				break
			}
			reply = raw
			break
		}
		a.log.Printf("回复(%s):%s", time.Since(t1).Round(time.Millisecond), reply)
		if reply == "" {
			a.log.Printf("回复始终是复读或被技能占用,本轮跳过")
			return nil
		}
	}
	a.emit("reply", reply)
	// 记入历史(纯文本;超出条数丢最旧的)
	a.history = append(a.history,
		omni.Message{Role: "user", Text: heard},
		omni.Message{Role: "assistant", Text: reply})
	if len(a.history) > maxHistory {
		a.history = a.history[len(a.history)-maxHistory:]
	}

	// 4) 分句流式 TTS + 播放:逐句合成并写入播放器,播放回调异步消费
	//    → 播第一句的同时合成后面的句子(首响大幅提前)。
	sents := splitSentences(reply)
	if len(sents) == 0 {
		sents = []string{reply}
	}
	t2 := time.Now()
	var (
		firstReady time.Duration
		audioSecs  float64
	)
	for i, s := range sents {
		ts := time.Now()
		pcm, err := a.tts.Synthesize(s)
		if err != nil {
			return fmt.Errorf("TTS(第 %d/%d 句): %w", i+1, len(sents), err)
		}
		synth := time.Since(ts)
		if i == 0 {
			firstReady = time.Since(t2)
		}
		audioSecs += float64(len(pcm)) / 2 / float64(tts.SampleRate)
		tw := time.Now()
		if _, err := a.play.Write(pcm); err != nil {
			return fmt.Errorf("播放(第 %d/%d 句): %w", i+1, len(sents), err)
		}
		a.log.Printf("TTS 第 %d/%d 句:合成 %s(%d 字节),写入 %s",
			i+1, len(sents), synth.Round(time.Millisecond), len(pcm), time.Since(tw).Round(time.Millisecond))
	}
	a.log.Printf("TTS %d 句 / %.2f 秒语音:首句就绪 %s,全部写入 %s",
		len(sents), audioSecs, firstReady.Round(time.Millisecond), time.Since(t2).Round(time.Millisecond))

	// 5) 等播完
	t3 := time.Now()
	if err := a.play.Drain(); err != nil {
		return fmt.Errorf("播放排空: %w", err)
	}
	a.log.Printf("播放完成(排空 %s,本轮共 %s)", time.Since(t3).Round(time.Millisecond), time.Since(tStart).Round(time.Millisecond))
	return nil
}

// encodePNG 把 capture.Frame(RGBA8)编码成 PNG。
func encodePNG(fr *capture.Frame) ([]byte, error) {
	img := &image.RGBA{
		Pix:    fr.Pix,
		Stride: fr.Width * 4,
		Rect:   image.Rect(0, 0, fr.Width, fr.Height),
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
