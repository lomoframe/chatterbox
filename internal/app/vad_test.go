//go:build linux && (amd64 || arm64)

package app

import (
	"math"
	"testing"
	"time"
)

const testRate = 16000

// silence 生成 dur 毫秒的静音(S16LE 单声道)。
func silence(dur time.Duration) []byte {
	return make([]byte, int(dur.Seconds()*float64(testRate))*2)
}

// tone 生成 dur 毫秒的 440Hz 正弦波(RMS ≈ 4000/√2 ≈ 2828)。
func tone(dur time.Duration) []byte {
	n := int(dur.Seconds() * float64(testRate))
	out := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := int16(4000 * math.Sin(2*math.Pi*440*float64(i)/float64(testRate)))
		out[i*2] = byte(v)
		out[i*2+1] = byte(uint16(v) >> 8)
	}
	return out
}

func TestVADBasic(t *testing.T) {
	v := NewVAD(VADConfig{}, testRate)
	pcm := append([]byte{}, silence(500*time.Millisecond)...)
	pcm = append(pcm, tone(800*time.Millisecond)...)
	pcm = append(pcm, silence(1000*time.Millisecond)...)

	got := v.Process(pcm)
	if len(got) != 1 {
		t.Fatalf("切出 %d 句,期望 1 句", len(got))
	}
	dur := float64(len(got[0])) / 2 / testRate
	// 0.8s 语音 + 最多 200ms 预录;尾部静音应被裁掉
	if dur < 0.8 || dur > 1.1 {
		t.Errorf("句子时长 %.2fs,期望约 0.8–1.0s", dur)
	}
}

func TestVADMinSpeech(t *testing.T) {
	v := NewVAD(VADConfig{}, testRate)
	pcm := append([]byte{}, silence(300*time.Millisecond)...)
	pcm = append(pcm, tone(100*time.Millisecond)...) // 短于 MinSpeech(300ms)
	pcm = append(pcm, silence(800*time.Millisecond)...)
	if got := v.Process(pcm); len(got) != 0 {
		t.Errorf("短促噪声不应成句,却切出 %d 句", len(got))
	}
}

func TestVADSplitTwo(t *testing.T) {
	v := NewVAD(VADConfig{}, testRate)
	pcm := append([]byte{}, silence(300*time.Millisecond)...)
	pcm = append(pcm, tone(500*time.Millisecond)...)
	pcm = append(pcm, silence(800*time.Millisecond)...) // > Hangover,断句
	pcm = append(pcm, tone(500*time.Millisecond)...)
	pcm = append(pcm, silence(800*time.Millisecond)...)
	got := v.Process(pcm)
	if len(got) != 2 {
		t.Fatalf("切出 %d 句,期望 2 句", len(got))
	}
	for i, u := range got {
		if d := float64(len(u)) / 2 / testRate; d < 0.5 || d > 0.8 {
			t.Errorf("第 %d 句时长 %.2fs,期望约 0.5–0.7s", i, d)
		}
	}
}

func TestVADMaxUtterance(t *testing.T) {
	v := NewVAD(VADConfig{MaxUtterance: 2 * time.Second}, testRate)
	pcm := append([]byte{}, tone(5*time.Second)...)
	pcm = append(pcm, silence(800*time.Millisecond)...)
	got := v.Process(pcm)
	if len(got) < 2 {
		t.Fatalf("持续长音应被强制切分,却只有 %d 句", len(got))
	}
	if d := float64(len(got[0])) / 2 / testRate; d < 1.9 || d > 2.1 {
		t.Errorf("强制切分的第一句时长 %.2fs,期望约 2s", d)
	}
}

func TestVADChunkedInput(t *testing.T) {
	// 分多次喂入(模拟 ReadTimeout 的不定长数据块)结果应与一次喂入相同
	v1 := NewVAD(VADConfig{}, testRate)
	v2 := NewVAD(VADConfig{}, testRate)
	pcm := append([]byte{}, silence(300*time.Millisecond)...)
	pcm = append(pcm, tone(500*time.Millisecond)...)
	pcm = append(pcm, silence(800*time.Millisecond)...)
	a := v1.Process(pcm)
	var b [][]byte
	for i := 0; i < len(pcm); i += 777 { // 奇怪的块大小,故意不对齐帧
		end := i + 777
		if end > len(pcm) {
			end = len(pcm)
		}
		b = append(b, v2.Process(pcm[i:end])...)
	}
	if len(a) != len(b) || len(a) != 1 {
		t.Fatalf("分块喂入结果不一致: %d vs %d 句", len(a), len(b))
	}
	if string(a[0]) != string(b[0]) {
		t.Errorf("分块喂入切出的句子内容不一致")
	}
}
