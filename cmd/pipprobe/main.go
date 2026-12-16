//go:build linux && (amd64 || arm64)

// Command pipprobe 验证 internal/pipe:采一段麦克风 PCM 并报告统计(可选存原始
// PCM),或向默认输出播一段正弦波。
//
//	pipprobe                          # 默认:采 2 秒并打印统计
//	pipprobe -record 3000 -save /tmp/mic.pcm
//	pipprobe -tone 500 -freq 440
package main

import (
	"flag"
	"fmt"
	"math"
	"os"
	"time"

	"chatterbox/internal/pipe"
)

func main() {
	target := flag.String("target", "", "PipeWire 目标节点(空 = 默认)")
	rate := flag.Int("rate", 16000, "采集采样率")
	recMS := flag.Int("record", 0, "采集毫秒数(0 = 不采集)")
	save := flag.String("save", "", "把采集的原始 S16LE 写入该文件")
	toneMS := flag.Int("tone", 0, "播放正弦波的毫秒数(0 = 不播放)")
	toneRate := flag.Int("tone-rate", 24000, "播放正弦波采样率")
	freq := flag.Float64("freq", 440, "正弦波频率 Hz")
	flag.Parse()

	if *recMS == 0 && *toneMS == 0 {
		*recMS = 2000
	}
	if *recMS > 0 {
		record(*target, *rate, *recMS, *save)
	}
	if *toneMS > 0 {
		tone(*target, *toneRate, *freq, *toneMS)
	}
}

func record(target string, rate, ms int, save string) {
	m, err := pipe.OpenMic(pipe.MicConfig{Target: target, Rate: rate, Channels: 1})
	if err != nil {
		fatal(err)
	}
	defer m.Close()
	fmt.Printf("采集流已打开:%dHz 单声道 S16LE,采 %d ms(目标节点=%q)\n", rate, ms, target)

	buf := make([]byte, 4096)
	var pcm []byte
	deadline := time.Now().Add(time.Duration(ms) * time.Millisecond)
	for time.Now().Before(deadline) {
		n, err := m.ReadTimeout(buf, 200*time.Millisecond)
		if err != nil {
			fatal(err)
		}
		if n > 0 {
			pcm = append(pcm, buf[:n]...)
		}
	}
	secs := float64(len(pcm)) / 2 / float64(rate)
	fmt.Printf("采到 %d 字节(约 %.2f 秒)\n", len(pcm), secs)

	var sumSq float64
	peak := 0
	nonzero := 0
	samples := len(pcm) / 2
	for i := 0; i+1 < len(pcm); i += 2 {
		v := int16(uint16(pcm[i]) | uint16(pcm[i+1])<<8)
		if v != 0 {
			nonzero++
		}
		av := int(v)
		if av < 0 {
			av = -av
		}
		if av > peak {
			peak = av
		}
		sumSq += float64(v) * float64(v)
	}
	if samples > 0 {
		rms := math.Sqrt(sumSq / float64(samples))
		fmt.Printf("RMS %.1f / 32768,峰值 %d,非零样本 %.1f%%\n",
			rms, peak, 100*float64(nonzero)/float64(samples))
	}
	if save != "" {
		if err := os.WriteFile(save, pcm, 0o644); err != nil {
			fatal(err)
		}
		fmt.Println("已写", save)
	}
}

func tone(target string, rate int, freq float64, ms int) {
	p, err := pipe.OpenPlayer(pipe.PlayerConfig{Target: target, Rate: rate, Channels: 1})
	if err != nil {
		fatal(err)
	}
	defer p.Close()
	n := rate * ms / 1000
	pcm := make([]byte, n*2)
	for i := 0; i < n; i++ {
		v := int16(8000 * math.Sin(2*math.Pi*freq*float64(i)/float64(rate)))
		pcm[i*2] = byte(v)
		pcm[i*2+1] = byte(v >> 8)
	}
	start := time.Now()
	w, err := p.Write(pcm)
	if err != nil {
		fatal(err)
	}
	if err := p.Drain(); err != nil {
		fatal(err)
	}
	fmt.Printf("已播放 %d 字节正弦波(%.0fHz,%dHz,%dms),写入+Drain 用时 %s\n",
		w, freq, rate, ms, time.Since(start).Round(time.Millisecond))
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "pipprobe:", err)
	os.Exit(1)
}
