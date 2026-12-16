//go:build linux && (amd64 || arm64)

package pipe

import (
	"io"
	"math"
	"strings"
	"testing"
	"time"
)

// TestLiveMic 从默认源采一小段 PCM;没有 PipeWire / 默认源时跳过。
func TestLiveMic(t *testing.T) {
	m, err := OpenMic(MicConfig{})
	if err != nil {
		t.Skipf("跳过: %v", err)
	}
	defer m.Close()
	if m.Rate() != 16000 || m.Channels() != 1 {
		t.Errorf("默认格式 = %dHz/%dch,期望 16000/1", m.Rate(), m.Channels())
	}
	buf := make([]byte, 3200) // 100ms @16k mono s16
	total := 0
	deadline := time.Now().Add(3 * time.Second)
	for total < 16000 && time.Now().Before(deadline) {
		n, err := m.ReadTimeout(buf, 300*time.Millisecond)
		if err == io.EOF {
			break
		}
		if err != nil {
			if strings.Contains(err.Error(), "no target node available") {
				t.Skipf("跳过: 没有可用的默认麦克风源(%v)", err)
			}
			t.Fatalf("ReadTimeout: %v", err)
		}
		total += n
	}
	if total == 0 {
		t.Skip("跳过:3 秒内默认源没有数据(可能没有可用麦克风)")
	}
	t.Logf("采到 %d 字节 S16LE(约 %.2f 秒)", total, float64(total)/2/16000)
}

// TestLivePlayer 向默认输出播 0.2 秒 440Hz 正弦波并等它播完。
func TestLivePlayer(t *testing.T) {
	p, err := OpenPlayer(PlayerConfig{})
	if err != nil {
		t.Skipf("跳过: %v", err)
	}
	defer p.Close()
	rate := p.Rate()
	n := rate / 5 // 200ms
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := int16(8000 * math.Sin(2*math.Pi*440*float64(i)/float64(rate)))
		pcm[i*2] = byte(v)
		pcm[i*2+1] = byte(v >> 8)
	}
	// 连续两轮 Write+Drain:验证 drain 后流会重新激活,第二轮不会卡死
	// (曾经的现象:第一轮结束后流停在 PAUSED,第二轮 Write 写满环形缓冲后死等)。
	for round := 1; round <= 2; round++ {
		t0 := time.Now()
		w, err := p.Write(pcm)
		if err != nil {
			t.Fatalf("第 %d 轮 Write: %v", round, err)
		}
		if w != len(pcm) {
			t.Errorf("第 %d 轮写入 %d 字节,期望 %d", round, w, len(pcm))
		}
		if err := p.Drain(); err != nil {
			t.Fatalf("第 %d 轮 Drain: %v", round, err)
		}
		t.Logf("第 %d 轮播放 %d 字节完成(%dHz,含排空共 %s)", round, w, rate, time.Since(t0).Round(time.Millisecond))
	}
}
