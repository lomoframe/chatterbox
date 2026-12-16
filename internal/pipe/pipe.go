//go:build linux && (amd64 || arm64)

// Package pipe 封装 PipeWire 音频(薄 cgo):麦克风采集与 PCM 播放。
//
// 格式统一为 S16LE(小端 16 位有符号)交织 PCM,默认单声道。
// 采集走默认源——SteamOS 上 wireplumber 只放行 loopback 节点
// ("Built-in Audio Capture" 等,链路里已带 AEC/降噪);可用 Target 指定节点。
package pipe

/*
#cgo CFLAGS: -I/usr/include/pipewire-0.3 -I/usr/include/spa-0.2
#cgo LDFLAGS: -lpipewire-0.3
#include <stdlib.h>
#include "pipe.h"
*/
import "C"

import (
	"fmt"
	"io"
	"runtime"
	"sync"
	"time"
	"unsafe"
)

// MicConfig 配置麦克风采集。
type MicConfig struct {
	Target   string // PipeWire 目标节点(target.object);空 = 默认源
	Rate     int    // 采样率,默认 16000
	Channels int    // 声道数,默认 1
}

// Mic 是 S16LE 交织 PCM 的采集流(实现 io.Reader)。
type Mic struct {
	mu     sync.RWMutex
	c      *C.pw_mic
	closed bool
	rate   int
	ch     int
}

// OpenMic 打开麦克风采集流。
func OpenMic(cfg MicConfig) (*Mic, error) {
	if cfg.Rate == 0 {
		cfg.Rate = 16000
	}
	if cfg.Channels == 0 {
		cfg.Channels = 1
	}
	var (
		cerr   [512]C.char
		target *C.char
	)
	if cfg.Target != "" {
		target = C.CString(cfg.Target)
		defer C.free(unsafe.Pointer(target))
	}
	c := C.pw_mic_new(target, C.uint32_t(cfg.Rate), C.uint32_t(cfg.Channels),
		&cerr[0], C.size_t(len(cerr)))
	if c == nil {
		return nil, fmt.Errorf("打开 PipeWire 麦克风流: %s", C.GoString(&cerr[0]))
	}
	return &Mic{c: c, rate: cfg.Rate, ch: cfg.Channels}, nil
}

// Rate 返回采样率;Channels 返回声道数。
func (m *Mic) Rate() int     { return m.rate }
func (m *Mic) Channels() int { return m.ch }

// ReadTimeout 同 Read,但最多等 timeout;超时返回 (0, nil)。
func (m *Mic) ReadTimeout(p []byte, timeout time.Duration) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	ms := int(timeout / time.Millisecond)
	if ms <= 0 {
		ms = 1
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	if m.closed {
		return 0, io.EOF
	}
	n := C.pw_mic_read(m.c, unsafe.Pointer(&p[0]), C.size_t(len(p)), C.int(ms))
	if n > 0 {
		return int(n), nil
	}
	if n == 0 {
		return 0, nil
	}
	if e := C.GoString(C.pw_mic_error(m.c)); e != "" {
		return 0, fmt.Errorf("PipeWire 采集流错误: %s", e)
	}
	return 0, io.EOF
}

// Read 阻塞读 PCM,直到有数据;Close 后返回 io.EOF。
func (m *Mic) Read(p []byte) (int, error) {
	for {
		n, err := m.ReadTimeout(p, 500*time.Millisecond)
		if err != nil || n > 0 {
			return n, err
		}
	}
}

// Close 关闭采集流并唤醒阻塞的 Read。最多等当前进行中的 ReadTimeout 返回。
func (m *Mic) Close() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.closed {
		return nil
	}
	m.closed = true
	C.pw_mic_close(m.c)
	m.c = nil
	return nil
}

// PlayerConfig 配置 PCM 播放。
type PlayerConfig struct {
	Target   string // PipeWire 目标节点;空 = 默认输出
	Rate     int    // 采样率,默认 24000(Qwen3-Omni TTS 典型输出)
	Channels int    // 声道数,默认 1
}

// Player 是 S16LE 交织 PCM 的播放流(实现 io.Writer)。
type Player struct {
	c    *C.pw_play
	rate int
	ch   int
}

// OpenPlayer 打开播放流(连默认输出或 Target)。
func OpenPlayer(cfg PlayerConfig) (*Player, error) {
	if cfg.Rate == 0 {
		cfg.Rate = 24000
	}
	if cfg.Channels == 0 {
		cfg.Channels = 1
	}
	var (
		cerr   [512]C.char
		target *C.char
	)
	if cfg.Target != "" {
		target = C.CString(cfg.Target)
		defer C.free(unsafe.Pointer(target))
	}
	c := C.pw_play_new(target, C.uint32_t(cfg.Rate), C.uint32_t(cfg.Channels),
		&cerr[0], C.size_t(len(cerr)))
	if c == nil {
		return nil, fmt.Errorf("打开 PipeWire 播放流: %s", C.GoString(&cerr[0]))
	}
	return &Player{c: c, rate: cfg.Rate, ch: cfg.Channels}, nil
}

// Rate 返回采样率;Channels 返回声道数。
func (p *Player) Rate() int     { return p.rate }
func (p *Player) Channels() int { return p.ch }

// writeStallTimeout 是 Write 持续无法写入任何字节的容忍上限(播放回调不消费)。
const writeStallTimeout = 10 * time.Second

// Write 写 S16LE 交织 PCM,阻塞直到写完(或出错)。
func (p *Player) Write(b []byte) (int, error) {
	total := 0
	lastProgress := time.Now()
	for total < len(b) {
		rest := b[total:]
		n := C.pw_play_write(p.c, unsafe.Pointer(&rest[0]), C.size_t(len(rest)), 200)
		runtime.KeepAlive(rest)
		if n > 0 {
			total += int(n)
			lastProgress = time.Now()
			continue
		}
		if n == 0 {
			if time.Since(lastProgress) > writeStallTimeout {
				return total, fmt.Errorf("播放流 %s 无进展(卡住):已写 %d/%d 字节",
					writeStallTimeout, total, len(b))
			}
			continue // 等空间超时,继续等
		}
		if e := C.GoString(C.pw_play_error(p.c)); e != "" {
			return total, fmt.Errorf("PipeWire 播放流错误: %s", e)
		}
		return total, io.ErrClosedPipe
	}
	return total, nil
}

// Drain 等已写入的音频播放完(排空)。
func (p *Player) Drain() error {
	var cerr [512]C.char
	if C.pw_play_drain(p.c, &cerr[0], C.size_t(len(cerr))) != 0 {
		return fmt.Errorf("排空播放流: %s", C.GoString(&cerr[0]))
	}
	return nil
}

// Close 关闭播放流。
func (p *Player) Close() error {
	if p.c != nil {
		C.pw_play_close(p.c)
		p.c = nil
	}
	return nil
}
