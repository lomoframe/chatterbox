// Package asr 本地语音识别:用 go-speech 的 Paraformer 引擎(Go + ONNX,支持中英混合)。
//
// onnxruntime 动态库由 purego 运行时加载,不需要 cgo;输入 16kHz 单声道
// S16LE PCM(VAD 切出的整句),输出文本(若装了标点模型会带标点)。
package asr

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/getcharzp/go-speech/asr/paraformer"
)

// SampleRate 是 ASR 输入的采样率(Hz)。
const SampleRate = 16000

// Config 配置本地 ASR。
type Config struct {
	// LibPath 是 onnxruntime 动态库路径(与 TTS 共用)。
	LibPath string
	// ModelDir 是 paraformer_weights 目录(含 model.int8.onnx / tokens.txt /
	// am.mvn,可选 punctuation_model.onnx / punctuation_tokens.json)。
	ModelDir string
	// NumThreads ONNX 线程数,0 = 默认。
	NumThreads int
}

// DefaultConfig 返回按约定安装位置(~/.local)的配置。
func DefaultConfig() Config {
	home, _ := os.UserHomeDir()
	return Config{
		LibPath:  filepath.Join(home, ".local", "lib", "chatterbox", "onnxruntime_"+runtime.GOARCH+".so"),
		ModelDir: filepath.Join(home, ".local", "share", "chatterbox", "paraformer_weights"),
	}
}

// Engine 是本地 ASR 引擎。
type Engine struct {
	mu sync.Mutex
	e  *paraformer.Engine
}

// New 加载 ONNX 运行时与 Paraformer 模型。
func New(cfg Config) (*Engine, error) {
	if cfg.LibPath == "" || cfg.ModelDir == "" {
		def := DefaultConfig()
		if cfg.LibPath == "" {
			cfg.LibPath = def.LibPath
		}
		if cfg.ModelDir == "" {
			cfg.ModelDir = def.ModelDir
		}
	}
	dir := strings.TrimRight(cfg.ModelDir, "/")
	pc := paraformer.Config{
		OnnxRuntimeLibPath: cfg.LibPath,
		ModelPath:          dir + "/model.int8.onnx",
		TokensPath:         dir + "/tokens.txt",
		CMVNPath:           dir + "/am.mvn",
		NumThreads:         cfg.NumThreads,
	}
	// 标点模型可选:权重存在就一并加载,让识别结果带标点(利于断句和 TTS)。
	pModel, pTokens := dir+"/punctuation_model.onnx", dir+"/punctuation_tokens.json"
	if fileExists(pModel) && fileExists(pTokens) {
		pc.PunctuationModelPath = pModel
		pc.PunctuationTokensPath = pTokens
	}
	e, err := paraformer.NewEngine(pc)
	if err != nil {
		return nil, fmt.Errorf("初始化 Paraformer ASR: %w", err)
	}
	return &Engine{e: e}, nil
}

// Transcribe 识别 16kHz 单声道 S16LE PCM,返回文本。
func (e *Engine) Transcribe(pcm16k []byte) (string, error) {
	if len(pcm16k) < 2 {
		return "", nil
	}
	samples := s16ToFloat32(pcm16k)
	e.mu.Lock()
	defer e.mu.Unlock()
	text, err := e.e.Transcribe(samples)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(text), nil
}

// Destroy 释放引擎资源。
func (e *Engine) Destroy() {
	if e.e != nil {
		e.e.Destroy()
		e.e = nil
	}
}

// s16ToFloat32 把 S16LE 小端样本转成 [-1,1] 的 float32(与模型输入一致)。
func s16ToFloat32(pcm []byte) []float32 {
	n := len(pcm) / 2
	out := make([]float32, n)
	for i := 0; i < n; i++ {
		v := int16(uint16(pcm[i*2]) | uint16(pcm[i*2+1])<<8)
		out[i] = float32(v) / 32768
	}
	return out
}

func fileExists(p string) bool {
	st, err := os.Stat(p)
	return err == nil && !st.IsDir()
}
