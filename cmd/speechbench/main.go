//go:build linux && (amd64 || arm64)

// Command speechbench 对比测试 go-speech 的两种 ASR 引擎(Paraformer / Whisper)
// 和两种 TTS 引擎(MeloTTS / Piper)的性能。
//
//	speechbench -kind tts -engine melotts -runs 5 -outdir /tmp/sb -- "你好"
//	speechbench -kind asr -engine paraformer -runs 5 /tmp/sb/melo_0_16k.wav
package main

import (
	"encoding/binary"
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/getcharzp/go-speech/asr/paraformer"
	"github.com/getcharzp/go-speech/asr/whisper"
	"github.com/getcharzp/go-speech/tts/melotts"
	"github.com/getcharzp/go-speech/tts/pipertts"
)

const asrRate = 16000

var defaultTTSTexts = []string{
	"你好呀，今天想玩点什么？",
	"你觉得这款游戏怎么样？操作上有什么技巧吗？",
	"这款游戏的画面风格很有特点，打击感也不错，不过前期资源比较紧张，建议先把武器升级到三级，再去挑战第二个头目。",
	"这个 boss 战真的很难，你可以试试用 parry 反击，然后接一个 heavy attack。",
}

func main() {
	home, _ := os.UserHomeDir()
	baseDir := filepath.Join(home, ".local", "share", "chatterbox")

	kind := flag.String("kind", "", "tts 或 asr")
	engine := flag.String("engine", "", "melotts|pipertts|paraformer|whisper")
	lib := flag.String("lib", filepath.Join(home, ".local", "lib", "chatterbox", "onnxruntime_"+runtime.GOARCH+".so"), "onnxruntime 动态库路径")
	weights := flag.String("weights", baseDir, "权重根目录(其下含 melo_weights 等)")
	modelDir := flag.String("model-dir", "", "直接指定模型目录(覆盖 -weights)")
	threads := flag.Int("threads", 0, "ONNX 线程数(0 = 默认)")
	runs := flag.Int("runs", 5, "计时轮数")
	warmup := flag.Int("warmup", 1, "预热轮数")
	outdir := flag.String("outdir", "", "TTS 输出 WAV 目录(同时写 16kHz 供 ASR 测试)")
	lang := flag.String("lang", "", "Whisper 语言(空 = 引擎默认中文)")
	maxTokens := flag.Int("max-tokens", 200, "Whisper 最大生成 token 数")
	flag.Parse()

	if *runs < 1 {
		*runs = 1
	}
	switch *kind {
	case "tts":
		if *engine != "melotts" && *engine != "pipertts" {
			fatal(fmt.Errorf("-kind tts 需要 -engine melotts 或 pipertts"))
		}
	case "asr":
		if *engine != "paraformer" && *engine != "whisper" {
			fatal(fmt.Errorf("-kind asr 需要 -engine paraformer 或 whisper"))
		}
	default:
		fatal(fmt.Errorf("-kind 需要 tts 或 asr"))
	}

	resolveDir := func(name string) string {
		if *modelDir != "" {
			return *modelDir
		}
		if name == "melotts" {
			name = "melo"
		}
		return filepath.Join(*weights, name+"_weights")
	}

	switch *kind {
	case "tts":
		texts := flag.Args()
		if len(texts) == 0 {
			texts = defaultTTSTexts
		}
		runTTS(*engine, *lib, resolveDir(*engine), *threads, *runs, *warmup, *outdir, texts)
	case "asr":
		wavs := flag.Args()
		if len(wavs) == 0 {
			fatal(fmt.Errorf("asr 需要至少一个 16kHz 单声道 16-bit WAV 路径"))
		}
		runASR(*engine, *lib, resolveDir(*engine), *threads, *runs, *warmup, *lang, *maxTokens, wavs)
	}
}

func runTTS(engine, lib, dir string, threads, runs, warmup int, outdir string, texts []string) {
	start := time.Now()
	var (
		melo  *melotts.Engine
		piper *pipertts.Engine
		err   error
		rate  = melotts.SampleRate
	)
	switch engine {
	case "melotts":
		melo, err = melotts.NewEngine(melotts.Config{
			OnnxRuntimeLibPath: lib,
			ModelPath:          dir + "/model.onnx",
			TokenPath:          dir + "/tokens.txt",
			LexiconPath:        dir + "/lexicon.txt",
			NumThreads:         threads,
		})
	case "pipertts":
		cfgPath := dir + "/zh_CN-xiao_ya-medium.onnx.json"
		piper, err = pipertts.NewEngine(pipertts.Config{
			OnnxRuntimeLibPath: lib,
			ModelPath:          dir + "/zh_CN-xiao_ya-medium.onnx",
			ConfigPath:         cfgPath,
		})
		if err == nil {
			var pc struct {
				Audio struct {
					SampleRate int `json:"sample_rate"`
				} `json:"audio"`
			}
			if b, e := os.ReadFile(cfgPath); e == nil && json.Unmarshal(b, &pc) == nil && pc.Audio.SampleRate > 0 {
				rate = pc.Audio.SampleRate
			}
		}
	}
	if err != nil {
		fatal(fmt.Errorf("%s 初始化失败: %w", engine, err))
	}
	load := time.Since(start)
	defer func() {
		if melo != nil {
			melo.Destroy()
		}
		if piper != nil {
			piper.Destroy()
		}
	}()

	fmt.Printf("== TTS %s (onnxruntime 线程: %s)\n", engine, threadDesc(threads))
	fmt.Printf("加载模型 %s, 采样率 %d Hz\n", round(load), rate)

	if outdir != "" {
		if err := os.MkdirAll(outdir, 0o755); err != nil {
			fatal(err)
		}
	}

	synth := func(text string) ([]float32, error) {
		switch engine {
		case "melotts":
			return melo.Synthesize(text, 1.0)
		default:
			return piper.Synthesize(text)
		}
	}

	for i, text := range texts {
		for w := 0; w < warmup; w++ {
			if _, err := synth(text); err != nil {
				fatal(fmt.Errorf("预热失败: %w", err))
			}
		}
		var samples []float32
		times := make([]time.Duration, 0, runs)
		for r := 0; r < runs; r++ {
			t0 := time.Now()
			out, err := synth(text)
			if err != nil {
				fatal(fmt.Errorf("合成失败: %w", err))
			}
			times = append(times, time.Since(t0))
			samples = out
		}
		audioSecs := float64(len(samples)) / float64(rate)
		med, min := medianMin(times)
		fmt.Printf("[%d] 文本(%d 字): %s\n", i, len([]rune(text)), text)
		fmt.Printf("    音频 %.2fs (%d 样本), 耗时 min %s / median %s / mean %s, RTF(median) %.3f\n",
			audioSecs, len(samples), round(min), round(med), round(mean(times)), med.Seconds()/audioSecs)
		if outdir != "" {
			pcm := floatToS16(samples)
			name := fmt.Sprintf("%s_%d", engine, i)
			writeWav(filepath.Join(outdir, name+".wav"), pcm, rate)
			writeWav(filepath.Join(outdir, name+"_16k.wav"), resampleS16(pcm, rate, asrRate), asrRate)
		}
	}
}

func runASR(engine, lib, dir string, threads, runs, warmup int, lang string, maxTokens int, wavs []string) {
	start := time.Now()
	var (
		para *paraformer.Engine
		whis *whisper.Engine
		err  error
	)
	switch engine {
	case "paraformer":
		pc := paraformer.Config{
			OnnxRuntimeLibPath: lib,
			ModelPath:          dir + "/model.int8.onnx",
			TokensPath:         dir + "/tokens.txt",
			CMVNPath:           dir + "/am.mvn",
			NumThreads:         threads,
		}
		pModel, pTokens := dir+"/punctuation_model.onnx", dir+"/punctuation_tokens.json"
		if fileExists(pModel) && fileExists(pTokens) {
			pc.PunctuationModelPath = pModel
			pc.PunctuationTokensPath = pTokens
		}
		para, err = paraformer.NewEngine(pc)
	case "whisper":
		wc := whisper.DefaultConfig()
		wc.OnnxRuntimeLibPath = lib
		wc.EncoderModelPath = dir + "/small_encoder_model.onnx"
		wc.DecoderModelPath = dir + "/small_decoder_model_merged.onnx"
		wc.TokensPath = dir + "/vocab.json"
		wc.AddedTokensPath = dir + "/added_tokens.json"
		wc.ModelLayers = 12
		wc.MaxTokens = maxTokens
		wc.NumThreads = threads
		whis, err = whisper.NewEngine(wc)
	}
	if err != nil {
		fatal(fmt.Errorf("%s 初始化失败: %w", engine, err))
	}
	load := time.Since(start)
	defer func() {
		if para != nil {
			para.Destroy()
		}
		if whis != nil {
			whis.Destroy()
		}
	}()

	fmt.Printf("== ASR %s (onnxruntime 线程: %s)\n", engine, threadDesc(threads))
	fmt.Printf("加载模型 %s\n", round(load))

	transcribe := func(samples []float32) (string, error) {
		switch engine {
		case "paraformer":
			return para.Transcribe(samples)
		default:
			var text string
			var err error
			if lang == "" {
				text, err = whis.Transcribe(samples)
			} else {
				text, err = whis.Transcribe(samples, whisper.TranscribeOption{Language: lang, Task: whisper.TaskTranscribe})
			}
			return strings.TrimSpace(text), err
		}
	}

	for i, path := range wavs {
		samples, err := readWav16kMono(path)
		if err != nil {
			fatal(fmt.Errorf("%s: %w", path, err))
		}
		audioSecs := float64(len(samples)) / asrRate
		for w := 0; w < warmup; w++ {
			if _, err := transcribe(samples); err != nil {
				fatal(fmt.Errorf("预热失败: %w", err))
			}
		}
		var text string
		times := make([]time.Duration, 0, runs)
		for r := 0; r < runs; r++ {
			t0 := time.Now()
			text, err = transcribe(samples)
			if err != nil {
				fatal(fmt.Errorf("识别失败: %w", err))
			}
			times = append(times, time.Since(t0))
		}
		med, min := medianMin(times)
		fmt.Printf("[%d] %s (%.2fs 音频)\n", i, filepath.Base(path), audioSecs)
		fmt.Printf("    耗时 min %s / median %s / mean %s, RTF(median) %.3f\n",
			round(min), round(med), round(mean(times)), med.Seconds()/audioSecs)
		fmt.Printf("    结果: %s\n", text)
	}
}

func readWav16kMono(path string) ([]float32, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("不是 WAV 文件")
	}
	var (
		rate, channels, bits int
		data                 []byte
	)
	for i := 12; i+8 <= len(b); {
		id := string(b[i : i+4])
		size := int(binary.LittleEndian.Uint32(b[i+4 : i+8]))
		body := b[i+8:]
		if size > len(body) {
			size = len(body)
		}
		switch id {
		case "fmt ":
			if size < 16 {
				return nil, fmt.Errorf("fmt 块过短")
			}
			channels = int(binary.LittleEndian.Uint16(body[2:4]))
			rate = int(binary.LittleEndian.Uint32(body[4:8]))
			bits = int(binary.LittleEndian.Uint16(body[14:16]))
		case "data":
			data = body[:size]
		}
		i += 8 + size
		if size%2 == 1 {
			i++
		}
	}
	if data == nil {
		return nil, fmt.Errorf("缺 data 块")
	}
	if rate != asrRate || channels != 1 || bits != 16 {
		return nil, fmt.Errorf("需要 16kHz 单声道 16-bit,实际 %dHz/%dch/%dbit", rate, channels, bits)
	}
	n := len(data) / 2
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		v := int16(uint16(data[i*2]) | uint16(data[i*2+1])<<8)
		out[i] = float32(v) / 32768
	}
	return out, nil
}

func writeWav(path string, pcm []byte, rate int) {
	out := make([]byte, 44+len(pcm))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], uint32(36+len(pcm)))
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:], 16)
	binary.LittleEndian.PutUint16(out[20:], 1)
	binary.LittleEndian.PutUint16(out[22:], 1)
	binary.LittleEndian.PutUint32(out[24:], uint32(rate))
	binary.LittleEndian.PutUint32(out[28:], uint32(rate*2))
	binary.LittleEndian.PutUint16(out[32:], 2)
	binary.LittleEndian.PutUint16(out[34:], 16)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:], uint32(len(pcm)))
	copy(out[44:], pcm)
	if err := os.WriteFile(path, out, 0o644); err != nil {
		fatal(err)
	}
}

func floatToS16(f []float32) []byte {
	out := make([]byte, len(f)*2)
	for i, v := range f {
		if v > 1 {
			v = 1
		} else if v < -1 {
			v = -1
		}
		s := int16(math.Round(float64(v) * 32767))
		binary.LittleEndian.PutUint16(out[i*2:], uint16(s))
	}
	return out
}

// resampleS16 线性插值重采样 S16LE 单声道。
func resampleS16(in []byte, srcRate, dstRate int) []byte {
	srcN := len(in) / 2
	dstN := srcN * dstRate / srcRate
	out := make([]byte, dstN*2)
	sample := func(i int) float64 {
		if i < 0 {
			i = 0
		}
		if i >= srcN {
			i = srcN - 1
		}
		return float64(int16(uint16(in[i*2]) | uint16(in[i*2+1])<<8))
	}
	ratio := float64(srcRate) / float64(dstRate)
	for i := 0; i < dstN; i++ {
		pos := float64(i) * ratio
		i0 := int(pos)
		frac := pos - float64(i0)
		v := int16(sample(i0)*(1-frac) + sample(i0+1)*frac)
		out[i*2] = byte(v)
		out[i*2+1] = byte(uint16(v) >> 8)
	}
	return out
}

func medianMin(ds []time.Duration) (time.Duration, time.Duration) {
	sorted := append([]time.Duration(nil), ds...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i] < sorted[j] })
	return sorted[len(sorted)/2], sorted[0]
}

func mean(ds []time.Duration) time.Duration {
	var sum time.Duration
	for _, d := range ds {
		sum += d
	}
	return sum / time.Duration(len(ds))
}

func round(d time.Duration) time.Duration {
	return d.Round(time.Millisecond)
}

func threadDesc(n int) string {
	if n <= 0 {
		return fmt.Sprintf("默认(%d 核可用)", runtime.NumCPU())
	}
	return fmt.Sprintf("%d", n)
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "speechbench:", err)
	os.Exit(1)
}
