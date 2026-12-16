//go:build linux && (amd64 || arm64)

// Command asrprobe 验证 internal/asr(本地 Paraformer,Go + ONNX):
// 可以直接识别 16k 单声道 WAV,也可以用本地 MeloTTS 合成一句话再重采样
// 到 16k 喂给 ASR 做“TTS→ASR”往返测试。
//
//	asrprobe -tts "你觉得这款游戏怎么样?"
//	asrprobe -wav ./zh-en.wav
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"time"

	"chatterbox/internal/asr"
	"chatterbox/internal/tts"
)

func main() {
	def := asr.DefaultConfig()
	lib := flag.String("lib", def.LibPath, "onnxruntime 动态库路径")
	modelDir := flag.String("model-dir", def.ModelDir, "paraformer_weights 目录")
	threads := flag.Int("threads", 0, "ASR ONNX 线程数(0 = 默认)")
	wavPath := flag.String("wav", "", "要识别的 WAV 文件(16kHz 单声道 16-bit)")
	ttsText := flag.String("tts", "", "先用本地 MeloTTS 合成这句话,再识别(往返测试)")
	flag.Parse()

	var pcm16k []byte
	switch {
	case *ttsText != "":
		te, err := tts.New(tts.DefaultConfig())
		if err != nil {
			fatal(fmt.Errorf("tts.New: %w", err))
		}
		defer te.Destroy()
		t0 := time.Now()
		speech, err := te.Synthesize(*ttsText)
		if err != nil {
			fatal(fmt.Errorf("Synthesize: %w", err))
		}
		fmt.Printf("TTS 合成 %.2f 秒语音(%s)\n", float64(len(speech))/2/float64(tts.SampleRate), time.Since(t0).Round(time.Millisecond))
		pcm16k = resample16k(speech)
	case *wavPath != "":
		raw, err := os.ReadFile(*wavPath)
		if err != nil {
			fatal(err)
		}
		pcm16k, err = wavData16kMono(raw)
		if err != nil {
			fatal(err)
		}
	default:
		fmt.Fprintln(os.Stderr, "asrprobe: 需要 -tts 文本 或 -wav 文件")
		os.Exit(2)
	}

	t1 := time.Now()
	e, err := asr.New(asr.Config{LibPath: *lib, ModelDir: *modelDir, NumThreads: *threads})
	if err != nil {
		fatal(err)
	}
	defer e.Destroy()
	load := time.Since(t1)

	t2 := time.Now()
	text, err := e.Transcribe(pcm16k)
	if err != nil {
		fatal(err)
	}
	fmt.Printf("ASR 加载模型 %s,识别 %s(%.2f 秒音频)\n",
		load.Round(time.Millisecond), time.Since(t2).Round(time.Millisecond), float64(len(pcm16k))/2/asr.SampleRate)
	fmt.Printf("识别结果: %s\n", text)
}

// wavData16kMono 从 WAV 里取 PCM 数据,校验 16kHz 单声道 16-bit。
func wavData16kMono(b []byte) ([]byte, error) {
	if len(b) < 44 || string(b[0:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, fmt.Errorf("不是 WAV 文件")
	}
	var (
		rate           int
		channels, bits int
		data           []byte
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
		return nil, fmt.Errorf("WAV 没有 data 块")
	}
	if rate != asr.SampleRate || channels != 1 || bits != 16 {
		return nil, fmt.Errorf("需要 16kHz 单声道 16-bit WAV,实际 %dHz/%dch/%dbit", rate, channels, bits)
	}
	return data, nil
}

// resample16k 把 44100Hz S16LE 单声道线性插值重采样到 16kHz。
func resample16k(in []byte) []byte {
	srcN := len(in) / 2
	dstN := srcN * asr.SampleRate / tts.SampleRate
	out := make([]byte, dstN*2)
	sample := func(i int) float64 {
		if i < 0 {
			i = 0
		}
		if i >= srcN {
			i = srcN - 1
		}
		v := int16(uint16(in[i*2]) | uint16(in[i*2+1])<<8)
		return float64(v)
	}
	ratio := float64(tts.SampleRate) / float64(asr.SampleRate)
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

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "asrprobe:", err)
	os.Exit(1)
}
