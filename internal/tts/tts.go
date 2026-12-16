// Package tts 本地语音合成:用 go-speech 的 MeloTTS 引擎(Go + ONNX,支持中英混合)。
//
// onnxruntime 动态库由 purego 在运行时加载,不需要 cgo;输出为 S16LE 单声道
// PCM,采样率 SampleRate(44100)。
package tts

import (
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/getcharzp/go-speech/tts/melotts"
)

// SampleRate 是 MeloTTS 的输出采样率(Hz,单声道)。
const SampleRate = melotts.SampleRate

// Config 配置本地 TTS。
type Config struct {
	// LibPath 是 onnxruntime 动态库路径(onnxruntime_amd64.so / onnxruntime_arm64.so)。
	LibPath string
	// ModelDir 是 melo_weights 目录(含 model.onnx / tokens.txt / lexicon.txt)。
	ModelDir string
	// Speed 语速,≤0 时用 1.0。
	Speed float32
	// NumThreads ONNX 线程数,0 = 默认。
	NumThreads int
}

// DefaultConfig 返回按约定安装位置(~/.local)的配置。
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		LibPath:  filepath.Join(home, ".local", "lib", "chatterbox", "onnxruntime_"+runtime.GOARCH+".so"),
		ModelDir: filepath.Join(home, ".local", "share", "chatterbox", "melo_weights"),
		Speed:    1.0,
	}
}

// Engine 是本地 TTS 引擎。
type Engine struct {
	mu    sync.Mutex
	e     *melotts.Engine
	speed float32
}

// New 加载 ONNX 运行时与模型。
func New(cfg Config) (*Engine, error) {
	if cfg.Speed <= 0 {
		cfg.Speed = 1.0
	}
	dir := strings.TrimRight(cfg.ModelDir, "/")
	me, err := melotts.NewEngine(melotts.Config{
		OnnxRuntimeLibPath: cfg.LibPath,
		ModelPath:          dir + "/model.onnx",
		TokenPath:          dir + "/tokens.txt",
		LexiconPath:        dir + "/lexicon.txt",
		NumThreads:         cfg.NumThreads,
	})
	if err != nil {
		return nil, fmt.Errorf("初始化 MeloTTS: %w", err)
	}
	return &Engine{e: me, speed: cfg.Speed}, nil
}

// Synthesize 合成文本,返回 S16LE 单声道 PCM(采样率 SampleRate)。
func (e *Engine) Synthesize(text string) ([]byte, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	f32, err := e.e.Synthesize(text, e.speed)
	if err != nil {
		return nil, err
	}
	return floatToS16(f32), nil
}

// Destroy 释放引擎资源。
func (e *Engine) Destroy() {
	if e.e != nil {
		e.e.Destroy()
	}
}

// floatToS16 把 [-1,1] 的 float32 样本截断后转成 S16LE 小端。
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

// EncodeWAV 给 S16LE 单声道 PCM 套上 WAV 头(44 字节)。
func EncodeWAV(pcm []byte, sampleRate int) []byte {
	const channels, bits = 1, 16
	dataSize := uint32(len(pcm))
	out := make([]byte, 44+len(pcm))
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:], 36+dataSize)
	copy(out[8:12], "WAVE")
	copy(out[12:16], "fmt ")
	binary.LittleEndian.PutUint32(out[16:], 16) // fmt 块大小
	binary.LittleEndian.PutUint16(out[20:], 1)  // PCM
	binary.LittleEndian.PutUint16(out[22:], channels)
	binary.LittleEndian.PutUint32(out[24:], uint32(sampleRate))
	binary.LittleEndian.PutUint32(out[28:], uint32(sampleRate*channels*bits/8)) // 字节率
	binary.LittleEndian.PutUint16(out[32:], channels*bits/8)                    // 块对齐
	binary.LittleEndian.PutUint16(out[34:], bits)
	copy(out[36:40], "data")
	binary.LittleEndian.PutUint32(out[40:], dataSize)
	copy(out[44:], pcm)
	return out
}
