package tts

import (
	"encoding/binary"
	"os"
	"testing"
)

func TestFloatToS16(t *testing.T) {
	in := []float32{-1.5, -1, -0.5, 0, 0.5, 1, 1.5}
	out := floatToS16(in)
	if len(out) != len(in)*2 {
		t.Fatalf("长度 %d,期望 %d", len(out), len(in)*2)
	}
	want := []int16{-32767, -32767, -16384, 0, 16384, 32767, 32767}
	for i, w := range want {
		got := int16(binary.LittleEndian.Uint16(out[i*2:]))
		if got != w {
			t.Errorf("样本 %d: got %d, want %d", i, got, w)
		}
	}
}

func TestEncodeWAV(t *testing.T) {
	pcm := []byte{1, 2, 3, 4, 5, 6, 7, 8}
	wav := EncodeWAV(pcm, 44100)
	if len(wav) != 44+len(pcm) {
		t.Fatalf("WAV 长度 %d,期望 %d", len(wav), 44+len(pcm))
	}
	if string(wav[0:4]) != "RIFF" || string(wav[8:12]) != "WAVE" || string(wav[36:40]) != "data" {
		t.Errorf("WAV 头标记不对: %q %q %q", wav[0:4], wav[8:12], wav[36:40])
	}
	if got := binary.LittleEndian.Uint32(wav[24:]); got != 44100 {
		t.Errorf("采样率字段 %d,期望 44100", got)
	}
	if got := binary.LittleEndian.Uint32(wav[40:]); got != uint32(len(pcm)) {
		t.Errorf("data 长度 %d,期望 %d", got, len(pcm))
	}
	if string(wav[44:]) != string(pcm) {
		t.Errorf("PCM 数据不一致")
	}
}

// TestLive 在装有 onnxruntime 库与 melo_weights 的机器上合成一段语音;否则跳过。
func TestLive(t *testing.T) {
	cfg := DefaultConfig()
	if _, err := os.Stat(cfg.LibPath); err != nil {
		t.Skipf("跳过: 没有 %s(%v)", cfg.LibPath, err)
	}
	if _, err := os.Stat(cfg.ModelDir + "/model.onnx"); err != nil {
		t.Skipf("跳过: 没有模型 %s(%v)", cfg.ModelDir, err)
	}
	e, err := New(cfg)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer e.Destroy()
	pcm, err := e.Synthesize("你好,我是话痨。")
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	if len(pcm) < 8000 {
		t.Errorf("PCM 太短: %d 字节", len(pcm))
	}
	t.Logf("合成 %d 字节 S16LE(约 %.2f 秒 @%dHz)", len(pcm), float64(len(pcm))/2/SampleRate, SampleRate)
}
