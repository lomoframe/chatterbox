//go:build linux && (amd64 || arm64)

// Package capture 编排取画面:通过 internal/kms + internal/grab 拿到当前扫描
// 输出的 dmabuf,零拷贝导入 Vulkan(internal/vk),跑 compute 着色器
// (裁剪 + 双线性降采样)后回读 RGBA8 小图。
//
// 对应 docs/capture-plan.md 的 Stage 0:不反畸变,直接裁取源画面的一块区域。
package capture

import (
	_ "embed"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"math"
	"os"
	"time"

	"golang.org/x/sys/unix"

	"chatterbox/internal/grab"
	"chatterbox/internal/kms"
	"chatterbox/internal/vk"
)

// debugCapture 在 CHATTERBOX_DEBUG 非空时打印导出元数据(真机排查用)。
var debugCapture = os.Getenv("CHATTERBOX_DEBUG") != ""

//go:embed shaders/crop.spv
var cropSPIRV []byte

// Config 配置一个 Capturer。
type Config struct {
	// CardPath 是 DRM 设备节点;空 = 自动找第一个可用的 /dev/dri/cardN。
	CardPath string
	// Crop 是源画面内的裁剪区(源像素坐标);零值 = 整幅画面。
	// VR 扫描输出通常是双眼并排,在 Frame 上可设为右眼半边。
	Crop image.Rectangle
	// MaxWidth 是输出图的最大宽度(像素);0 = 默认 1024。高度按裁剪区比例缩放。
	MaxWidth int
	// Flip180 为 true 时把裁剪区旋转 180° 采样(Steam Frame 每眼画面在扫描
	// 输出里是倒置的,单眼裁剪时应打开)。
	Flip180 bool
}

// Frame 是一帧已降采样的静帧。
type Frame struct {
	Width  int
	Height int
	Pix    []byte // RGBA8,行主序,长度 = Width*Height*4
}

// pushParams 与 shaders/crop.comp 的 push_constant 布局一致(28 字节)。
type pushParams struct {
	srcX, srcY, srcW, srcH float32
	dstW, dstH             uint32
	flip                   uint32
}

const pushSize = 28

func (p pushParams) bytes() []byte {
	b := make([]byte, pushSize)
	binary.LittleEndian.PutUint32(b[0:], math.Float32bits(p.srcX))
	binary.LittleEndian.PutUint32(b[4:], math.Float32bits(p.srcY))
	binary.LittleEndian.PutUint32(b[8:], math.Float32bits(p.srcW))
	binary.LittleEndian.PutUint32(b[12:], math.Float32bits(p.srcH))
	binary.LittleEndian.PutUint32(b[16:], p.dstW)
	binary.LittleEndian.PutUint32(b[20:], p.dstH)
	binary.LittleEndian.PutUint32(b[24:], p.flip)
	return b
}

// dstSize 由源裁剪区尺寸与 maxW 算出输出尺寸:不超过 maxW、保持宽高比、不放大。
func dstSize(cropW, cropH, maxW int) (int, int) {
	dw := cropW
	if maxW > 0 && dw > maxW {
		dw = maxW
	}
	dh := int(math.Round(float64(cropH) * float64(dw) / float64(cropW)))
	if dh < 1 {
		dh = 1
	}
	return dw, dh
}

type bufferEntry struct {
	img      *vk.Image
	lastUsed time.Duration
}

// Capturer 持有一份 DRM 卡、Vulkan 设备、管线与 buffer 缓存。
type Capturer struct {
	cfg       Config
	card      *kms.Card
	scanout   kms.Scanout
	dev       *vk.Device
	pipe      *vk.Pipeline
	grabber   *grab.Grabber
	useHelper bool
	buffers   map[uint64]*bufferEntry
}

// New 打开 DRM、探测扫描输出、初始化 Vulkan 与管线。
func New(cfg Config) (*Capturer, error) {
	if cfg.MaxWidth == 0 {
		cfg.MaxWidth = 1024
	}
	if cfg.MaxWidth < 0 {
		return nil, fmt.Errorf("MaxWidth = %d 不合法", cfg.MaxWidth)
	}
	var (
		card *kms.Card
		err  error
	)
	if cfg.CardPath != "" {
		card, err = kms.Open(cfg.CardPath)
	} else {
		card, _, err = kms.OpenFirst()
	}
	if err != nil {
		return nil, err
	}
	s, err := card.Scanout()
	if err != nil {
		_ = card.Close()
		return nil, err
	}
	dev, err := vk.Init()
	if err != nil {
		_ = card.Close()
		return nil, err
	}
	pipe, err := dev.NewPipeline(cropSPIRV, pushSize)
	if err != nil {
		dev.Close()
		_ = card.Close()
		return nil, err
	}
	return &Capturer{
		cfg:     cfg,
		card:    card,
		scanout: s,
		dev:     dev,
		pipe:    pipe,
		buffers: make(map[uint64]*bufferEntry),
	}, nil
}

// Scanout 返回启动时探测到的显示输出信息。
func (c *Capturer) Scanout() kms.Scanout { return c.scanout }

// SetCrop 修改源裁剪区(像素坐标);零值 = 整幅画面。
func (c *Capturer) SetCrop(rect image.Rectangle) { c.cfg.Crop = rect }

// Close 释放全部资源。
func (c *Capturer) Close() error {
	for ino, b := range c.buffers {
		c.dev.FreeImage(b.img)
		delete(c.buffers, ino)
	}
	c.dev.FreePipeline(c.pipe)
	c.dev.Close()
	var err error
	if c.grabber != nil {
		err = c.grabber.Close()
		c.grabber = nil
	}
	if cerr := c.card.Close(); err == nil {
		err = cerr
	}
	return err
}

// Grab 取当前正在扫描的画面并降采样为一帧 RGBA8。
func (c *Capturer) Grab() (*Frame, error) {
	fbID, err := c.card.PlaneFB(c.scanout.Plane)
	if err != nil {
		return nil, err
	}
	if fbID == 0 {
		return nil, errors.New("扫描输出 plane 当前没有挂载 framebuffer")
	}
	exp, err := c.exportFB(fbID)
	if err != nil {
		return nil, err
	}
	if debugCapture {
		fmt.Fprintf(os.Stderr, "capture: fb=%d %dx%d fourcc=0x%08x modifier=0x%x pitch=%d offset=%d\n",
			fbID, exp.Width, exp.Height, exp.PixelFormat, exp.Modifier, exp.Pitch, exp.Offset)
	}
	// dma-buf 支持 poll:POLLIN 表示最后一个 fence 已 signal(合成器画完了)。
	// 读半帧防护;超时就直接读,真机(UBWC)上是关键一步。
	waitIdle(exp.FD, 50*time.Millisecond)
	img, err := c.imageFor(exp)
	if err != nil {
		return nil, err
	}

	rect := c.cfg.Crop
	if rect.Empty() {
		rect = image.Rect(0, 0, exp.Width, exp.Height)
	}
	rect = rect.Intersect(image.Rect(0, 0, exp.Width, exp.Height))
	if rect.Empty() {
		return nil, fmt.Errorf("裁剪区 %v 与源画面 %dx%d 没有交集", c.cfg.Crop, exp.Width, exp.Height)
	}
	dw, dh := dstSize(rect.Dx(), rect.Dy(), c.cfg.MaxWidth)
	var flip uint32
	if c.cfg.Flip180 {
		flip = 1
	}
	push := pushParams{
		srcX: float32(rect.Min.X), srcY: float32(rect.Min.Y),
		srcW: float32(rect.Dx()), srcH: float32(rect.Dy()),
		dstW: uint32(dw), dstH: uint32(dh),
		flip: flip,
	}.bytes()
	pix, err := c.dev.Run(c.pipe, img, push, (dw+7)/8, (dh+7)/8, dw*dh*4)
	if err != nil {
		return nil, err
	}
	return &Frame{Width: dw, Height: dh, Pix: pix}, nil
}

// exportFB 导出 framebuffer:先直接试(本进程有 CAP_SYS_ADMIN 时可行),
// 内核隐藏 handle 时改用 helper(之后一直走 helper)。
func (c *Capturer) exportFB(fbID uint32) (kms.Exported, error) {
	if !c.useHelper {
		exp, err := c.card.ExportFB(fbID)
		if err == nil {
			return exp, nil
		}
		if !errors.Is(err, kms.ErrHidden) {
			return kms.Exported{}, err
		}
		c.useHelper = true
	}
	if c.grabber == nil {
		if !grab.HelperReady() {
			return kms.Exported{}, fmt.Errorf("%w:chatterbox-grab 未安装或未授权(先运行 scripts/install-helper.sh)", kms.ErrHidden)
		}
		g, err := grab.Start(c.card.Path())
		if err != nil {
			return kms.Exported{}, err
		}
		c.grabber = g
	}
	exp, err := c.grabber.Export(fbID)
	if err != nil {
		// helper 可能挂了;丢掉,下次重启
		_ = c.grabber.Close()
		c.grabber = nil
		return kms.Exported{}, err
	}
	return exp, nil
}

// waitIdle 轮询 dmabuf 等合成器把这一帧画完(poll 的 POLLIN = 最后 fence 已 signal)。
func waitIdle(fd int, timeout time.Duration) {
	fds := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	_, _ = unix.Poll(fds, int(timeout/time.Millisecond))
}

// bufferMaxCache 是缓存上限;合成器通常只在少数几个 buffer 间翻转。
const bufferMaxCache = 8

// imageFor 返回 exp 对应 dmabuf 的 vk.Image:按 dma-buf inode 缓存,
// 同一 buffer(合成器翻转的同一批)只导入一次。会关闭 exp.FD。
func (c *Capturer) imageFor(exp kms.Exported) (*vk.Image, error) {
	var st unix.Stat_t
	if err := unix.Fstat(exp.FD, &st); err != nil {
		_ = unix.Close(exp.FD)
		return nil, fmt.Errorf("fstat dmabuf: %w", err)
	}
	ino := st.Ino
	now := kms.MonotonicNow()
	if b, ok := c.buffers[ino]; ok {
		_ = unix.Close(exp.FD)
		b.lastUsed = now
		return b.img, nil
	}
	img, err := c.dev.ImportImage(vk.DMABuf{
		FD:       exp.FD,
		Width:    exp.Width,
		Height:   exp.Height,
		FourCC:   exp.PixelFormat,
		Modifier: exp.Modifier,
		Pitch:    exp.Pitch,
		Offset:   exp.Offset,
	})
	_ = unix.Close(exp.FD)
	if err != nil {
		return nil, err
	}
	if len(c.buffers) >= bufferMaxCache {
		c.evictOldest()
	}
	c.buffers[ino] = &bufferEntry{img: img, lastUsed: now}
	return img, nil
}

func (c *Capturer) evictOldest() {
	var (
		oldest uint64
		oldT   time.Duration
		first  = true
	)
	for ino, b := range c.buffers {
		if first || b.lastUsed < oldT {
			oldest, oldT, first = ino, b.lastUsed, false
		}
	}
	if !first {
		c.dev.FreeImage(c.buffers[oldest].img)
		delete(c.buffers, oldest)
	}
}
