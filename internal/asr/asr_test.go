//go:build linux && (amd64 || arm64)

package asr

import (
	"math"
	"os"
	"strings"
	"testing"

	"chatterbox/internal/tts"
)

func TestS16ToFloat32(t *testing.T) {
	pcm := []byte{0x00, 0x80, 0xFF, 0x7F, 0x00, 0x00} // -32768, 32767, 0
	f := s16ToFloat32(pcm)
	if len(f) != 3 {
		t.Fatalf("len = %d,期望 3", len(f))
	}
	if math.Abs(float64(f[0]+1)) > 1e-6 {
		t.Errorf("f[0] = %v,期望 -1", f[0])
	}
	if f[1] <= 0.999 || f[1] > 1 {
		t.Errorf("f[1] = %v,期望 ≈1", f[1])
	}
	if f[2] != 0 {
		t.Errorf("f[2] = %v,期望 0", f[2])
	}
}

// resample16k 把 44100Hz(tts.SampleRate)S16LE 单声道线性插值重采样到 16kHz。
func resample16k(in []byte) []byte {
	srcN := len(in) / 2
	dstN := srcN * SampleRate / tts.SampleRate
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
	ratio := float64(tts.SampleRate) / float64(SampleRate)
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

// TestLive 用本地 MeloTTS 合成一句语音,重采样到 16k 后交给 Paraformer 识别。
// 需要本地 TTS/ASR 权重;默认跳过,设置 CHATTERBOX_LIVE=1 才跑。
func TestLive(t *testing.T) {
	if os.Getenv("CHATTERBOX_LIVE") == "" {
		t.Skip("设置 CHATTERBOX_LIVE=1 才跑本地 ASR 实时测试(需要 TTS/ASR 权重)")
	}
	te, err := tts.New(tts.DefaultConfig())
	if err != nil {
		t.Fatalf("tts.New: %v", err)
	}
	defer te.Destroy()
	ae, err := New(Config{})
	if err != nil {
		t.Fatalf("asr.New: %v", err)
	}
	defer ae.Destroy()

	const want = "你觉得这款游戏怎么样"
	speech, err := te.Synthesize(want + "?")
	if err != nil {
		t.Fatalf("Synthesize: %v", err)
	}
	got, err := ae.Transcribe(resample16k(speech))
	if err != nil {
		t.Fatalf("Transcribe: %v", err)
	}
	t.Logf("识别结果: %q", got)
	if strings.TrimSpace(got) == "" {
		t.Error("识别结果为空")
	}
}
