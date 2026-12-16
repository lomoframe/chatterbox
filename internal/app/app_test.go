//go:build linux && (amd64 || arm64)

package app

import (
	"context"
	"os"
	"testing"
	"time"

	"chatterbox/internal/pipe"
	"chatterbox/internal/tts"
)

// resample16k 把 44100Hz(tts.SampleRate)S16LE 单声道线性插值重采样到 16kHz。
func resample16k(in []byte) []byte {
	srcN := len(in) / 2
	dstN := srcN * micRate / tts.SampleRate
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
	ratio := float64(tts.SampleRate) / float64(micRate)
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

// TestHandleUtteranceLive 用本地 MeloTTS 合成一句"用户语音",重采样到 16k 后
// 走完整 handleUtterance:ASR → 对话 → TTS → 播放。需要内网 omni、本地 TTS 模型
// 与音频输出;默认跳过,设置 CHATTERBOX_LIVE=1 才跑。
func TestHandleUtteranceLive(t *testing.T) {
	if os.Getenv("CHATTERBOX_LIVE") == "" {
		t.Skip("设置 CHATTERBOX_LIVE=1 才跑真实链路的测试(需要 Ollama / TTS 模型 / 音频输出)")
	}
	a, err := New(Config{NoScreen: true})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	defer a.Close()

	pl, err := pipe.OpenPlayer(a.cfg.Player)
	if err != nil {
		t.Fatalf("OpenPlayer: %v", err)
	}
	defer pl.Close()
	a.play = pl

	// 合成"用户说的话"并重采样到麦克风格式(16k)
	speech44, err := a.tts.Synthesize("用一句话介绍一下节奏光剑这个游戏,简短一点。")
	if err != nil {
		t.Fatalf("合成测试语音: %v", err)
	}
	utt := resample16k(speech44)
	t.Logf("测试语音 %d 字节(%.2f 秒 @16kHz)", len(utt), float64(len(utt))/2/micRate)

	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if err := a.handleUtterance(ctx, utt); err != nil {
		t.Fatalf("handleUtterance: %v", err)
	}
	if len(a.history) != 2 {
		t.Fatalf("历史条数 %d,期望 2", len(a.history))
	}
	if a.history[0].Role != "user" || a.history[0].Text == "" {
		t.Errorf("历史里的用户文本为空: %+v", a.history[0])
	}
	if a.history[1].Role != "assistant" || a.history[1].Text == "" {
		t.Errorf("历史里的助手回复为空: %+v", a.history[1])
	}
	t.Logf("听到: %s", a.history[0].Text)
	t.Logf("回复: %s", a.history[1].Text)
}
