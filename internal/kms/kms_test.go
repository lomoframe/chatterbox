//go:build linux && (amd64 || arm64)

package kms

import (
	"errors"
	"testing"
	"time"
	"unsafe"

	"golang.org/x/sys/unix"
)

// 期望值来自 gcc 直接编译 /usr/include/drm/{drm.h,drm_mode.h} 的结果
// (x86_64;arm64 LP64 布局相同)。改动 ABI 结构体时这里会先报警。
func TestABI(t *testing.T) {
	ioctls := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"SET_CLIENT_CAP", ioctlSetClientCap, 0x4010640d},
		{"GEM_CLOSE", ioctlGEMClose, 0x40086409},
		{"WAIT_VBLANK", ioctlWaitVblank, 0xc018643a},
		{"MODE_GETRESOURCES", ioctlModeGetRes, 0xc04064a0},
		{"MODE_GETCRTC", ioctlModeGetCrtc, 0xc06864a1},
		{"MODE_GETPLANERESOURCES", ioctlModeGetPlaneRes, 0xc01064b5},
		{"MODE_GETPLANE", ioctlModeGetPlane, 0xc02064b6},
		{"MODE_GETFB2", ioctlModeGetFB2, 0xc06864ce},
		{"PRIME_HANDLE_TO_FD", ioctlPrimeHandleToFD, 0xc00c642d},
	}
	for _, tt := range ioctls {
		if tt.got != tt.want {
			t.Errorf("ioctl %s = 0x%x,期望 0x%x", tt.name, tt.got, tt.want)
		}
	}

	sizes := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"drm_set_client_cap", unsafe.Sizeof(drmSetClientCap{}), 16},
		{"drm_gem_close", unsafe.Sizeof(drmGEMClose{}), 8},
		{"drm_wait_vblank", unsafe.Sizeof(drmWaitVblank{}), 24},
		{"drm_mode_card_res", unsafe.Sizeof(drmModeCardRes{}), 64},
		{"drm_mode_crtc", unsafe.Sizeof(drmModeCrtc{}), 104},
		{"drm_mode_modeinfo", unsafe.Sizeof(drmModeModeInfo{}), 68},
		{"drm_mode_get_plane_res", unsafe.Sizeof(drmModeGetPlaneRes{}), 16},
		{"drm_mode_get_plane", unsafe.Sizeof(drmModeGetPlane{}), 32},
		{"drm_mode_fb_cmd2", unsafe.Sizeof(drmModeFBCmd2{}), 104},
		{"drm_prime_handle", unsafe.Sizeof(drmPrimeHandle{}), 12},
	}
	for _, tt := range sizes {
		if tt.got != tt.want {
			t.Errorf("sizeof %s = %d,期望 %d", tt.name, tt.got, tt.want)
		}
	}

	var (
		crtc    drmModeCrtc
		plane   drmModeGetPlane
		fb2     drmModeFBCmd2
		wv      drmWaitVblank
		cardRes drmModeCardRes
		prime   drmPrimeHandle
	)
	offsets := []struct {
		name string
		got  uintptr
		want uintptr
	}{
		{"drm_mode_crtc.mode_valid", unsafe.Offsetof(crtc.ModeValid), 32},
		{"drm_mode_crtc.mode", unsafe.Offsetof(crtc.Mode), 36},
		{"drm_mode_get_plane.crtc_id", unsafe.Offsetof(plane.CRTCID), 4},
		{"drm_mode_get_plane.fb_id", unsafe.Offsetof(plane.FBID), 8},
		{"drm_mode_fb_cmd2.width", unsafe.Offsetof(fb2.Width), 4},
		{"drm_mode_fb_cmd2.height", unsafe.Offsetof(fb2.Height), 8},
		{"drm_wait_vblank.TVSec", unsafe.Offsetof(wv.TVSec), 8},
		{"drm_wait_vblank.TVUsec", unsafe.Offsetof(wv.TVUsec), 16},
		{"drm_mode_card_res.crtc_id_ptr", unsafe.Offsetof(cardRes.CRTCIDPtr), 8},
		{"drm_mode_card_res.count_crtcs", unsafe.Offsetof(cardRes.CountCRTCs), 36},
		{"drm_prime_handle.fd", unsafe.Offsetof(prime.FD), 8},
	}
	for _, tt := range offsets {
		if tt.got != tt.want {
			t.Errorf("offset %s = %d,期望 %d", tt.name, tt.got, tt.want)
		}
	}
}

func TestModeRefresh(t *testing.T) {
	cases := []struct {
		name string
		mode drmModeModeInfo
		want float64
	}{
		{"由像素时钟推算", drmModeModeInfo{Clock: 100000, HTotal: 2000, VTotal: 1000}, 50},
		{"缺 total 时退回 vrefresh", drmModeModeInfo{VRefresh: 60}, 60},
		{"只有 vtotal 缺失", drmModeModeInfo{HTotal: 2000, VRefresh: 59}, 59},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			if got := modeRefresh(&tt.mode); got != tt.want {
				t.Errorf("modeRefresh = %v,期望 %v", got, tt.want)
			}
		})
	}
}

func TestOpenMissing(t *testing.T) {
	if _, err := Open("/dev/dri/does-not-exist"); err == nil {
		t.Fatal("Open 不存在的节点应当报错")
	} else if !errors.Is(err, unix.ENOENT) {
		t.Errorf("错误未包装 ENOENT: %v", err)
	}
}

// TestLiveScanout 在真实 DRM 设备上探测并等两次 vblank;
// 没有可用设备节点(或没有活动显示输出)的机器上自动跳过。
func TestLiveScanout(t *testing.T) {
	card, path, err := OpenFirst()
	if err != nil {
		t.Skipf("跳过实时测试: %v", err)
	}
	defer card.Close()

	s, err := card.Scanout()
	if errors.Is(err, ErrNoActiveCRTC) || errors.Is(err, ErrNoScanoutPlane) {
		t.Skipf("跳过实时测试:%s 上没有活动的扫描输出(%v)", path, err)
	}
	if err != nil {
		t.Fatalf("Scanout: %v", err)
	}
	t.Logf("%s: crtc=%d(index %d) plane=%d %dx%d @ %.2f Hz",
		path, s.CRTC, s.CRTCIndex, s.Plane, s.Width, s.Height, s.Refresh)
	if s.Width <= 0 || s.Height <= 0 || s.Refresh <= 0 {
		t.Errorf("Scanout 结果异常: %+v", s)
	}
	fbID, err := card.PlaneFB(s.Plane)
	if err != nil {
		t.Errorf("PlaneFB: %v", err)
	}
	if fbID != 0 {
		exp, err := card.ExportFB(fbID)
		switch {
		case err == nil:
			_ = unix.Close(exp.FD)
			if exp.Width <= 0 || exp.Height <= 0 {
				t.Errorf("ExportFB 结果异常: %+v", exp)
			}
		case errors.Is(err, ErrHidden):
			// 非特权进程的预期:内核隐藏 GEM handle
		default:
			t.Errorf("ExportFB: %v", err)
		}
	}

	t1, err := card.WaitVblank(s)
	if err != nil {
		t.Fatalf("WaitVblank: %v", err)
	}
	t2, err := card.WaitVblank(s)
	if err != nil {
		t.Fatalf("WaitVblank: %v", err)
	}
	gap := t2 - t1
	if gap <= 0 {
		t.Errorf("两次 vblank 时间未递增: %v -> %v", t1, t2)
	}
	// 72–144Hz 面板间隔 7–14 ms,留足余量防调度抖动误报。
	if gap < time.Millisecond || gap > time.Second {
		t.Errorf("两次 vblank 间隔异常: %v", gap)
	}
	if now := MonotonicNow(); now-t2 > time.Second || t2-now > time.Second {
		t.Errorf("vblank 时间戳与 CLOCK_MONOTONIC 偏差过大: t2=%v now=%v", t2, now)
	}
}
