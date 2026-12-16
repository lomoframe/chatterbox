//go:build linux && (amd64 || arm64)

package app

import (
	"math"
	"time"
)

// VADConfig 能量门限 VAD 的参数(0 值使用默认)。
type VADConfig struct {
	Threshold    int           // 触发门限:S16 样本的 RMS,0 = 600
	Hangover     time.Duration // 尾音静音多久算一句结束,0 = 600ms
	MinSpeech    time.Duration // 短于此的语音(噪声)丢弃,0 = 300ms
	MaxUtterance time.Duration // 一句最长,0 = 15s(超过强制切分)
	Preroll      time.Duration // 说话前保留的预录,避免切掉句首,0 = 200ms
}

const vadFrameMS = 20 // 按 20ms 一帧计算能量

const (
	vadIdle = iota
	vadSpeech
)

// VAD 用能量门限把持续的 S16LE 单声道 PCM 流切成一句句话。
// 非并发安全:单个 goroutine 调用。
type VAD struct {
	cfg      VADConfig
	rate     int
	frameLen int // 一帧的字节数

	buf     []byte // 还没攒够一帧的残余
	state   int    // vadIdle / vadSpeech
	pre     []byte // 空闲时滚动的预录
	utt     []byte // 正在收集的一句
	loudLen int    // utt 中最后一个"响"帧结束处(用于去掉尾巴静音)
	silent  int    // 连续静音帧数
}

// NewVAD 创建 VAD。rate 是 PCM 采样率(Hz,单声道 16 位)。
func NewVAD(cfg VADConfig, rate int) *VAD {
	if cfg.Threshold <= 0 {
		cfg.Threshold = 600
	}
	if cfg.Hangover <= 0 {
		cfg.Hangover = 600 * time.Millisecond
	}
	if cfg.MinSpeech <= 0 {
		cfg.MinSpeech = 300 * time.Millisecond
	}
	if cfg.MaxUtterance <= 0 {
		cfg.MaxUtterance = 15 * time.Second
	}
	if cfg.Preroll <= 0 {
		cfg.Preroll = 200 * time.Millisecond
	}
	return &VAD{cfg: cfg, rate: rate, frameLen: rate * 2 * vadFrameMS / 1000}
}

func (v *VAD) durBytes(d time.Duration) int {
	return int(d.Seconds() * float64(v.rate) * 2)
}

// Reset 清空状态(比如丢弃处理期间积压的音频后调用)。
func (v *VAD) Reset() {
	v.buf = v.buf[:0]
	v.state = vadIdle
	v.pre = v.pre[:0]
	v.utt = v.utt[:0]
	v.loudLen = 0
	v.silent = 0
}

// Process 吞入一块 PCM,返回刚切出来的完整句子(可能 0 条或多条)。
func (v *VAD) Process(pcm []byte) [][]byte {
	v.buf = append(v.buf, pcm...)
	var out [][]byte
	for len(v.buf) >= v.frameLen {
		frame := v.buf[:v.frameLen]
		v.buf = v.buf[v.frameLen:]
		if done := v.frame(frame); done != nil {
			out = append(out, done)
		}
	}
	return out
}

// frame 处理一帧,若凑完整句则返回它(独立拷贝)。
func (v *VAD) frame(f []byte) []byte {
	rms := rmsS16(f)
	if v.state == vadIdle {
		v.pre = append(v.pre, f...)
		if maxPre := v.durBytes(v.cfg.Preroll); len(v.pre) > maxPre {
			copy(v.pre, v.pre[len(v.pre)-maxPre:])
			v.pre = v.pre[:maxPre]
		}
		if rms >= v.cfg.Threshold {
			v.state = vadSpeech
			v.silent = 0
			v.utt = append(v.utt[:0], v.pre...)
			v.loudLen = len(v.utt)
			v.pre = v.pre[:0]
		}
		return nil
	}

	// 说话中
	v.utt = append(v.utt, f...)
	if rms >= v.cfg.Threshold {
		v.silent = 0
		v.loudLen = len(v.utt)
	} else {
		v.silent++
	}
	hangoverFrames := int(v.cfg.Hangover / (time.Duration(vadFrameMS) * time.Millisecond))
	if v.silent >= hangoverFrames || len(v.utt) >= v.durBytes(v.cfg.MaxUtterance) {
		done := append([]byte(nil), v.utt[:v.loudLen]...)
		v.state = vadIdle
		v.silent = 0
		v.utt = v.utt[:0]
		v.loudLen = 0
		if len(done) >= v.durBytes(v.cfg.MinSpeech) {
			return done
		}
		return nil
	}
	return nil
}

// rmsS16 计算一帧 S16LE 样本的 RMS。
func rmsS16(f []byte) int {
	n := len(f) / 2
	if n == 0 {
		return 0
	}
	var sum float64
	for i := 0; i < n; i++ {
		s := int16(uint16(f[i*2]) | uint16(f[i*2+1])<<8)
		sum += float64(s) * float64(s)
	}
	return int(math.Sqrt(sum / float64(n)))
}
