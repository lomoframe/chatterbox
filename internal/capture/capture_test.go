//go:build linux && (amd64 || arm64)

package capture

import (
	"encoding/binary"
	"errors"
	"image"
	"math"
	"testing"
	"unsafe"

	"golang.org/x/sys/unix"

	"chatterbox/internal/kms"
	"chatterbox/internal/vk"
)

func TestDstSize(t *testing.T) {
	cases := []struct {
		name              string
		cropW, cropH, max int
		wantW, wantH      int
	}{
		{"桌面超宽", 5120, 1440, 1024, 1024, 288},
		{"VR 单眼方屏", 2160, 2160, 1024, 1024, 1024},
		{"小于上限不放大", 640, 360, 1024, 640, 360},
		{"极扁也至少 1 行", 1000, 1, 512, 512, 1},
		{"maxW 为 0 时全尺寸", 300, 200, 0, 300, 200},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			w, h := dstSize(tt.cropW, tt.cropH, tt.max)
			if w != tt.wantW || h != tt.wantH {
				t.Errorf("dstSize(%d,%d,%d) = %d×%d,期望 %d×%d",
					tt.cropW, tt.cropH, tt.max, w, h, tt.wantW, tt.wantH)
			}
		})
	}
}

func TestPushParams(t *testing.T) {
	b := pushParams{srcX: 1, srcY: 2, srcW: 100, srcH: 50, dstW: 64, dstH: 32, flip: 1}.bytes()
	if len(b) != pushSize {
		t.Fatalf("push 长度 %d,期望 %d", len(b), pushSize)
	}
	check := func(name string, off int, want uint32) {
		t.Helper()
		if got := binary.LittleEndian.Uint32(b[off:]); got != want {
			t.Errorf("%s: got 0x%x, want 0x%x", name, got, want)
		}
	}
	check("srcX", 0, math.Float32bits(1))
	check("srcY", 4, math.Float32bits(2))
	check("srcW", 8, math.Float32bits(100))
	check("srcH", 12, math.Float32bits(50))
	check("dstW", 16, 64)
	check("dstH", 20, 32)
	check("flip", 24, 1)
}

// ---- udmabuf 测试辅助:无需权限创建 linear dmabuf(真机/特权路径之外的本地验证) ----

const udmabufCreateIoctl = uintptr(1<<30 | (24 << 16) | ('u' << 8) | 0x42) // _IOW('u', 0x42, struct udmabuf_create)

type udmabufCreate struct {
	memfd  uint32
	flags  uint32
	offset uint64
	size   uint64
}

var _ = unsafe.Sizeof(udmabufCreate{})

// udmabufNew 创建一个 linear dmabuf;返回 dmabuf fd、memfd 的可写映射和清理函数。
func udmabufNew(size int) (dbufFD int, mapped []byte, cleanup func(), err error) {
	ufd, err := unix.Open("/dev/udmabuf", unix.O_RDWR|unix.O_CLOEXEC, 0)
	if err != nil {
		return -1, nil, nil, err
	}
	defer unix.Close(ufd)
	mfd, err := unix.MemfdCreate("chatterbox-capture-test", unix.MFD_CLOEXEC|unix.MFD_ALLOW_SEALING)
	if err != nil {
		return -1, nil, nil, err
	}
	if err := unix.Ftruncate(mfd, int64(size)); err != nil {
		_ = unix.Close(mfd)
		return -1, nil, nil, err
	}
	// udmabuf 要求 memfd 有 F_SEAL_SHRINK 且没有 F_SEAL_WRITE/F_SEAL_FUTURE_WRITE
	if _, err := unix.FcntlInt(uintptr(mfd), unix.F_ADD_SEALS, unix.F_SEAL_SHRINK); err != nil {
		_ = unix.Close(mfd)
		return -1, nil, nil, err
	}
	data, err := unix.Mmap(mfd, 0, size, unix.PROT_READ|unix.PROT_WRITE, unix.MAP_SHARED)
	if err != nil {
		_ = unix.Close(mfd)
		return -1, nil, nil, err
	}
	req := udmabufCreate{memfd: uint32(mfd), size: uint64(size)}
	fd, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(ufd), udmabufCreateIoctl, uintptr(unsafe.Pointer(&req)))
	if errno != 0 {
		_ = unix.Munmap(data)
		_ = unix.Close(mfd)
		return -1, nil, nil, errno
	}
	cleanup = func() {
		_ = unix.Munmap(data)
		_ = unix.Close(mfd)
	}
	return int(fd), data, cleanup, nil
}

// TestVulkanShaderDMABuf 用 udmabuf 造的 linear dmabuf 验证完整链路:
// Vulkan 导入(显式 modifier=0)+ crop.comp(裁剪/双线性降采样)+ 回读。
func TestVulkanShaderDMABuf(t *testing.T) {
	const w, h = 256, 128
	const pitch = w * 4
	const size = pitch * h
	dfd, data, cleanup, err := udmabufNew(size)
	if err != nil {
		t.Skipf("跳过:无法创建 udmabuf(%v)", err)
	}
	defer cleanup()
	defer unix.Close(dfd)

	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			i := y*pitch + x*4
			data[i+0] = byte(x)     // R
			data[i+1] = byte(y)     // G
			data[i+2] = byte(x ^ y) // B
			data[i+3] = 255
		}
	}

	dev, err := vk.Init()
	if err != nil {
		t.Skipf("跳过:vk.Init: %v", err)
	}
	defer dev.Close()
	pipe, err := dev.NewPipeline(cropSPIRV, pushSize)
	if err != nil {
		t.Fatalf("NewPipeline: %v", err)
	}
	defer dev.FreePipeline(pipe)

	// 'AB24' = ABGR8888 → VK_FORMAT_R8G8B8A8_UNORM,内存字节即 RGBA 顺序。
	img, err := dev.ImportImage(vk.DMABuf{
		FD: dfd, Width: w, Height: h,
		FourCC: 0x34324241, Modifier: 0, Pitch: pitch, Offset: 0,
	})
	if err != nil {
		t.Fatalf("ImportImage: %v", err)
	}
	defer dev.FreeImage(img)

	// (a) 1:1 整幅:输出应逐字节等于输入(alpha 固定 255)
	push := pushParams{srcX: 0, srcY: 0, srcW: w, srcH: h, dstW: w, dstH: h}.bytes()
	out, err := dev.Run(pipe, img, push, (w+7)/8, (h+7)/8, w*h*4)
	if err != nil {
		t.Fatalf("Run(1:1): %v", err)
	}
	for i := 0; i < w*h; i++ {
		for ch := 0; ch < 3; ch++ {
			if out[i*4+ch] != data[i*4+ch] {
				t.Fatalf("1:1 像素 %d 通道 %d: got %d want %d", i, ch, out[i*4+ch], data[i*4+ch])
			}
		}
		if out[i*4+3] != 255 {
			t.Fatalf("alpha = %d, want 255", out[i*4+3])
		}
	}

	// (b) 子区域 1:1 裁剪:rect=(64,32)-(192,96) → 128×64
	rect := image.Rect(64, 32, 192, 96)
	push = pushParams{
		srcX: float32(rect.Min.X), srcY: float32(rect.Min.Y),
		srcW: float32(rect.Dx()), srcH: float32(rect.Dy()),
		dstW: uint32(rect.Dx()), dstH: uint32(rect.Dy()),
	}.bytes()
	out, err = dev.Run(pipe, img, push, (rect.Dx()+7)/8, (rect.Dy()+7)/8, rect.Dx()*rect.Dy()*4)
	if err != nil {
		t.Fatalf("Run(crop): %v", err)
	}
	for y := 0; y < rect.Dy(); y++ {
		for x := 0; x < rect.Dx(); x++ {
			si := (rect.Min.Y+y)*pitch + (rect.Min.X+x)*4
			oi := (y*rect.Dx() + x) * 4
			for ch := 0; ch < 3; ch++ {
				if out[oi+ch] != data[si+ch] {
					t.Fatalf("crop 像素 (%d,%d) 通道 %d: got %d want %d", x, y, ch, out[oi+ch], data[si+ch])
				}
			}
		}
	}

	// (c) 2× 降采样:256×128 → 128×64,双线性在精确 2× 下等于 2×2 盒平均
	push = pushParams{srcX: 0, srcY: 0, srcW: w, srcH: h, dstW: w / 2, dstH: h / 2}.bytes()
	out, err = dev.Run(pipe, img, push, (w/2+7)/8, (h/2+7)/8, (w/2)*(h/2)*4)
	if err != nil {
		t.Fatalf("Run(down): %v", err)
	}
	for y := 0; y < h/2; y++ {
		for x := 0; x < w/2; x++ {
			oi := (y*(w/2) + x) * 4
			for ch := 0; ch < 3; ch++ {
				sum := int(data[(2*y)*pitch+(2*x)*4+ch]) +
					int(data[(2*y)*pitch+(2*x+1)*4+ch]) +
					int(data[(2*y+1)*pitch+(2*x)*4+ch]) +
					int(data[(2*y+1)*pitch+(2*x+1)*4+ch])
				want := (sum + 2) / 4
				got := int(out[oi+ch])
				if got < want-1 || got > want+1 {
					t.Fatalf("down 像素 (%d,%d) 通道 %d: got %d,2×2 平均 %d", x, y, ch, got, want)
				}
			}
		}
	}

	// (d) 180° 翻转:1:1 整幅 + flip=1 → 输出 (x,y) 等于输入 (w-1-x, h-1-y)
	push = pushParams{srcX: 0, srcY: 0, srcW: w, srcH: h, dstW: w, dstH: h, flip: 1}.bytes()
	out, err = dev.Run(pipe, img, push, (w+7)/8, (h+7)/8, w*h*4)
	if err != nil {
		t.Fatalf("Run(flip): %v", err)
	}
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			si := (h-1-y)*pitch + (w-1-x)*4
			oi := (y*w + x) * 4
			for ch := 0; ch < 3; ch++ {
				if out[oi+ch] != data[si+ch] {
					t.Fatalf("flip 像素 (%d,%d) 通道 %d: got %d want %d", x, y, ch, out[oi+ch], data[si+ch])
				}
			}
		}
	}
}

// TestGrabLive 走完整链路:DRM 扫描输出 → 导出 → Vulkan → 小图。
// 需要可用设备 + 活动扫描输出 + 导出权限(本进程特权或已安装 helper),否则跳过。
func TestGrabLive(t *testing.T) {
	c, err := New(Config{MaxWidth: 512})
	if err != nil {
		t.Skipf("跳过: %v", err)
	}
	defer c.Close()
	fr, err := c.Grab()
	if errors.Is(err, kms.ErrHidden) {
		t.Skipf("跳过:无导出权限且 helper 未就绪(%v)", err)
	}
	if err != nil {
		t.Fatalf("Grab: %v", err)
	}
	t.Logf("抓取成功:%d×%d(%d 字节)", fr.Width, fr.Height, len(fr.Pix))
	if fr.Width <= 0 || fr.Height <= 0 || len(fr.Pix) != fr.Width*fr.Height*4 {
		t.Errorf("帧尺寸异常: %dx%d, len=%d", fr.Width, fr.Height, len(fr.Pix))
	}
	if fr.Width > 512 {
		t.Errorf("输出宽度 %d 超过 MaxWidth 512", fr.Width)
	}
}
