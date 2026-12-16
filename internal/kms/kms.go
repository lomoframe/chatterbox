//go:build linux && (amd64 || arm64)

// Package kms 封装 Linux DRM/KMS 的只读探测:找到 VR 合成器正在扫描输出的
// 显示输出(带活动模式的 CRTC + framebuffer 最大的 plane),并按 vblank 节拍
// 查询当前正在扫描的 framebuffer。全程只读,不做任何模式设置。
//
// 机制参考 framecorder(src/kms.rs:GETRESOURCES → GETCRTC → GETPLANERESOURCES
// → GETPLANE → GETFB2 → WAIT_VBLANK,1–5 fps 静帧用途下无需其高优先级队列与
// 编码那一套),代码为本项目自行实现。
package kms

import (
	"errors"
	"fmt"
	"runtime"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// DefaultCard 是默认的 DRM 设备节点。
const DefaultCard = "/dev/dri/card0"

var (
	// ErrNoActiveCRTC 表示没有任何 CRTC 处于活动状态(VR 合成器/头显未运行)。
	ErrNoActiveCRTC = errors.New("没有活动的显示输出(合成器或头显未运行)")
	// ErrNoScanoutPlane 表示活动 CRTC 上没有正在扫描输出的 plane。
	ErrNoScanoutPlane = errors.New("没有正在扫描输出的 plane(VR 合成器未运行)")
)

// Card 是一个打开的 DRM 设备节点。
type Card struct {
	fd   int
	path string
}

// Open 打开 path 指向的 DRM 设备节点并启用 universal planes 能力。
// path 为空时使用 DefaultCard。
func Open(path string) (*Card, error) {
	if path == "" {
		path = DefaultCard
	}
	fd, err := unix.Open(path, unix.O_RDWR|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		if errors.Is(err, unix.EACCES) || errors.Is(err, unix.EPERM) {
			return nil, fmt.Errorf("打开 %s: %w(需要 video 组权限或已登录的图形会话)", path, err)
		}
		return nil, fmt.Errorf("打开 %s: %w", path, err)
	}
	c := &Card{fd: fd, path: path}
	if err := c.setClientCap(drmClientCapUniversalPlanes, 1); err != nil {
		_ = c.Close()
		return nil, fmt.Errorf("打开 %s: 启用 universal planes: %w", path, err)
	}
	return c, nil
}

// OpenFirst 依次尝试 /dev/dri/card0..card7,返回第一个能打开的节点及其路径。
// 给开发机(设备名可能是 card1 等)与测试用;Steam Frame 上用 Open(DefaultCard)。
func OpenFirst() (*Card, string, error) {
	for i := range 8 {
		p := fmt.Sprintf("/dev/dri/card%d", i)
		c, err := Open(p)
		if err == nil {
			return c, p, nil
		}
		if !errors.Is(err, unix.ENOENT) {
			return nil, "", err // 节点存在但打不开(权限等),把原因报出来
		}
	}
	return nil, "", errors.New("没有找到可用的 /dev/dri/cardN 节点")
}

// Close 关闭设备节点。可重复调用。
func (c *Card) Close() error {
	if c.fd < 0 {
		return nil
	}
	err := unix.Close(c.fd)
	c.fd = -1
	return err
}

func (c *Card) ioctl(req uintptr, arg unsafe.Pointer) error {
	if _, _, errno := unix.Syscall(unix.SYS_IOCTL, uintptr(c.fd), req, uintptr(arg)); errno != 0 {
		return errno
	}
	return nil
}

func (c *Card) setClientCap(capability, value uint64) error {
	req := drmSetClientCap{Capability: capability, Value: value}
	return c.ioctl(ioctlSetClientCap, unsafe.Pointer(&req))
}

// slicePtr 返回切片首元素地址(空切片返回 0),供 UAPI 的 __u64 指针字段传递。
func slicePtr(s []uint32) uint64 {
	if len(s) == 0 {
		return 0
	}
	return uint64(uintptr(unsafe.Pointer(&s[0])))
}

// crtcIDs 返回设备的 CRTC 列表;下标即 WAIT_VBLANK 用的高 CRTC 序号。
func (c *Card) crtcIDs() ([]uint32, error) {
	// UAPI 约定:先不带数组调用拿数量,再带上数组调用拿 id。
	// 两次调用之间数量可能被热插拔改变,重试到稳定。
	for range 3 {
		var res drmModeCardRes
		if err := c.ioctl(ioctlModeGetRes, unsafe.Pointer(&res)); err != nil {
			return nil, fmt.Errorf("GETRESOURCES: %w", err)
		}
		if res.CountCRTCs == 0 {
			return nil, nil
		}
		fbs := make([]uint32, res.CountFBs)
		crtcs := make([]uint32, res.CountCRTCs)
		conns := make([]uint32, res.CountConnectors)
		encs := make([]uint32, res.CountEncoders)
		res.FBIDPtr = slicePtr(fbs)
		res.CRTCIDPtr = slicePtr(crtcs)
		res.ConnectorIDPtr = slicePtr(conns)
		res.EncoderIDPtr = slicePtr(encs)
		err := c.ioctl(ioctlModeGetRes, unsafe.Pointer(&res))
		runtime.KeepAlive(fbs)
		runtime.KeepAlive(crtcs)
		runtime.KeepAlive(conns)
		runtime.KeepAlive(encs)
		if err != nil {
			return nil, fmt.Errorf("GETRESOURCES: %w", err)
		}
		if uint32(len(fbs)) == res.CountFBs && uint32(len(crtcs)) == res.CountCRTCs &&
			uint32(len(conns)) == res.CountConnectors && uint32(len(encs)) == res.CountEncoders {
			return crtcs, nil
		}
	}
	return nil, errors.New("GETRESOURCES: 资源数量在探测期间持续变化")
}

// planeIDs 返回设备的全部 plane 列表(依赖 Open 时启用的 universal planes)。
func (c *Card) planeIDs() ([]uint32, error) {
	var res drmModeGetPlaneRes
	if err := c.ioctl(ioctlModeGetPlaneRes, unsafe.Pointer(&res)); err != nil {
		return nil, fmt.Errorf("GETPLANERESOURCES: %w", err)
	}
	if res.CountPlanes == 0 {
		return nil, nil
	}
	ids := make([]uint32, res.CountPlanes)
	res.PlaneIDPtr = slicePtr(ids)
	err := c.ioctl(ioctlModeGetPlaneRes, unsafe.Pointer(&res))
	runtime.KeepAlive(ids)
	if err != nil {
		return nil, fmt.Errorf("GETPLANERESOURCES: %w", err)
	}
	if uint32(len(ids)) != res.CountPlanes {
		return nil, fmt.Errorf("GETPLANERESOURCES: 期望 %d 个 plane,内核报告 %d 个", len(ids), res.CountPlanes)
	}
	return ids, nil
}

func (c *Card) getCrtc(id uint32) (drmModeCrtc, error) {
	crtc := drmModeCrtc{CRTCID: id}
	if err := c.ioctl(ioctlModeGetCrtc, unsafe.Pointer(&crtc)); err != nil {
		return drmModeCrtc{}, fmt.Errorf("GETCRTC %d: %w", id, err)
	}
	return crtc, nil
}

func (c *Card) getPlane(id uint32) (drmModeGetPlane, error) {
	pl := drmModeGetPlane{PlaneID: id}
	if err := c.ioctl(ioctlModeGetPlane, unsafe.Pointer(&pl)); err != nil {
		return drmModeGetPlane{}, fmt.Errorf("GETPLANE %d: %w", id, err)
	}
	return pl, nil
}

// getFB2 读取 framebuffer 元数据(宽高/格式等)。
// GETFB2 返回的全新 GEM handle 用完立即关闭,避免内核对象泄漏。
func (c *Card) getFB2(id uint32) (drmModeFBCmd2, error) {
	fb := drmModeFBCmd2{FBID: id}
	if err := c.ioctl(ioctlModeGetFB2, unsafe.Pointer(&fb)); err != nil {
		return drmModeFBCmd2{}, fmt.Errorf("GETFB2 %d: %w", id, err)
	}
	closed := make(map[uint32]bool, len(fb.Handles))
	for _, h := range fb.Handles {
		if h == 0 || closed[h] {
			continue // 同一 handle 可能被多个 plane 共用,只关一次
		}
		closed[h] = true
		closeReq := drmGEMClose{Handle: h}
		_ = c.ioctl(ioctlGEMClose, unsafe.Pointer(&closeReq)) // 关闭失败不影响元数据
	}
	return fb, nil
}

// Scanout 描述当前由合成器驱动的显示输出。
type Scanout struct {
	CRTC      uint32  // 活动 CRTC 的对象 id
	CRTCIndex uint32  // 该 CRTC 在资源列表中的序号(WAIT_VBLANK 的高 CRTC 号)
	Plane     uint32  // 扫描输出的 plane(framebuffer 最大者,通常是合成器输出而非光标)
	Width     int     // 面板宽度(px)
	Height    int     // 面板高度(px)
	Refresh   float64 // 刷新率(Hz),由像素时钟与 h/v total 推算
}

// Scanout 探测当前活动的显示输出:找第一个带活动模式的 CRTC,
// 再找挂在该 CRTC 上 framebuffer 最大的 plane(跳过光标之类的小 buffer)。
func (c *Card) Scanout() (Scanout, error) {
	ids, err := c.crtcIDs()
	if err != nil {
		return Scanout{}, err
	}
	var (
		active drmModeCrtc
		index  uint32
		found  bool
	)
	for i, id := range ids {
		crtc, err := c.getCrtc(id)
		if err != nil {
			continue // 个别 CRTC 读不到不影响探测其余的
		}
		if crtc.ModeValid == 0 {
			continue
		}
		active, index, found = crtc, uint32(i), true
		break
	}
	if !found {
		return Scanout{}, ErrNoActiveCRTC
	}

	plane, err := c.scanoutPlane(active.CRTCID)
	if err != nil {
		return Scanout{}, err
	}

	return Scanout{
		CRTC:      active.CRTCID,
		CRTCIndex: index,
		Plane:     plane,
		Width:     int(active.Mode.HDisplay),
		Height:    int(active.Mode.VDisplay),
		Refresh:   modeRefresh(&active.Mode),
	}, nil
}

func (c *Card) scanoutPlane(crtcID uint32) (uint32, error) {
	ids, err := c.planeIDs()
	if err != nil {
		return 0, err
	}
	var (
		bestID   uint32
		bestArea uint64
		found    bool
	)
	for _, id := range ids {
		pl, err := c.getPlane(id)
		if err != nil {
			continue
		}
		if pl.CRTCID != crtcID || pl.FBID == 0 {
			continue
		}
		var area uint64
		if fb, err := c.getFB2(pl.FBID); err == nil {
			area = uint64(fb.Width) * uint64(fb.Height)
		}
		if !found || area > bestArea {
			bestID, bestArea, found = id, area, true
		}
	}
	if !found {
		return 0, ErrNoScanoutPlane
	}
	return bestID, nil
}

// modeRefresh 由像素时钟(kHz)与 h/v total 算出精确刷新率(Hz),
// 缺失时退回驱动给的近似 vrefresh(与 framecorder 的算法一致)。
func modeRefresh(m *drmModeModeInfo) float64 {
	if m.HTotal > 0 && m.VTotal > 0 {
		return float64(m.Clock) * 1000 / (float64(m.HTotal) * float64(m.VTotal))
	}
	return float64(m.VRefresh)
}

// WaitVblank 阻塞到 s 对应 CRTC 的下一次 vblank,返回该次 vblank 的
// CLOCK_MONOTONIC 时间(自开机起的时长,与 MonotonicNow 同基准)。
// 等待被信号打断(EINTR)时自动重试。
//
// 驱动没有初始化 vblank 时(WAIT_VBLANK 返回 EOPNOTSUPP/ENOTTY,例如 nvidia
// 专有驱动:dev->num_crtcs == 0),退化为按 Scanout.Refresh 的单帧周期休眠,
// 返回唤醒时刻——对 1–5 fps 的静帧采集只是节拍近似,不影响正确性(帧同步由
// dmabuf fence 保证)。现代替代 API DRM_IOCTL_CRTC_QUEUE_SEQUENCE(0x3c)
// 在同样条件下也不可用,暂不实现。
func (c *Card) WaitVblank(s Scanout) (time.Duration, error) {
	if s.CRTCIndex > drmVblankHighCRTCMax {
		return 0, fmt.Errorf("CRTC 序号 %d 超出 WAIT_VBLANK 可编码范围", s.CRTCIndex)
	}
	for {
		wv := drmWaitVblank{
			Type:     drmVblankRelative | s.CRTCIndex<<drmVblankHighCRTCShift,
			Sequence: 1, // 相对当前位置等 1 个 vblank
		}
		err := c.ioctl(ioctlWaitVblank, unsafe.Pointer(&wv))
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOTTY) {
				return pacedWait(s), nil
			}
			return 0, fmt.Errorf("WAIT_VBLANK: %w", err)
		}
		if wv.TVSec == 0 && wv.TVUsec == 0 {
			return MonotonicNow(), nil // 内核没回填时间戳时退回当前时钟
		}
		return time.Duration(wv.TVSec)*time.Second + time.Duration(wv.TVUsec)*time.Microsecond, nil
	}
}

// pacedWait 是不支持 vblank 事件时的近似节拍:睡一个刷新周期。
func pacedWait(s Scanout) time.Duration {
	if s.Refresh > 0 {
		time.Sleep(time.Duration(float64(time.Second) / s.Refresh))
	}
	return MonotonicNow()
}

// PlaneFB 返回 plane 当前挂载的 framebuffer id(0 表示当前没有挂载)。
func (c *Card) PlaneFB(plane uint32) (uint32, error) {
	pl, err := c.getPlane(plane)
	if err != nil {
		return 0, err
	}
	return pl.FBID, nil
}

// MonotonicNow 返回 CLOCK_MONOTONIC 的当前读数,与 WaitVblank 的返回值同基准。
func MonotonicNow() time.Duration {
	var ts unix.Timespec
	_ = unix.ClockGettime(unix.CLOCK_MONOTONIC, &ts)
	return time.Duration(ts.Sec)*time.Second + time.Duration(ts.Nsec)
}
