//go:build linux && (amd64 || arm64)

package kms

import "unsafe"

// 本文件逐字节对照 Linux DRM 内核 UAPI 头文件(/usr/include/drm/drm.h 与
// drm_mode.h)手写:Go 字段顺序与 C 结构体一致,ioctl 号按 _IOC 位布局由
// 结构体尺寸算出(amd64 与 arm64 的 LP64 布局相同)。kms_test.go 里的
// TestABI 用 C 头文件编译出的值核对这些定义。

const (
	iocWrite = 1
	iocRead  = 2

	drmIoctlBase = 'd'

	iocNrBits   = 8
	iocTypeBits = 8
	iocSizeBits = 14

	iocNrShift   = 0
	iocTypeShift = iocNrShift + iocNrBits
	iocSizeShift = iocTypeShift + iocTypeBits
	iocDirShift  = iocSizeShift + iocSizeBits
)

// ioc 复刻 <asm-generic/ioctl.h> 的 _IOC 宏。
func ioc(dir, nr, size uintptr) uintptr {
	return dir<<iocDirShift | drmIoctlBase<<iocTypeShift | nr<<iocNrShift | size<<iocSizeShift
}

// DRM ioctl 号(drm.h):请求号 = _IOWR/_IOW('d', 序号, 结构体类型),
// 内嵌的结构体尺寸必须与内核 UAPI 完全一致。
var (
	ioctlSetClientCap    = ioc(iocWrite, 0x0d, unsafe.Sizeof(drmSetClientCap{}))
	ioctlGEMClose        = ioc(iocWrite, 0x09, unsafe.Sizeof(drmGEMClose{}))
	ioctlWaitVblank      = ioc(iocRead|iocWrite, 0x3a, unsafe.Sizeof(drmWaitVblank{}))
	ioctlModeGetRes      = ioc(iocRead|iocWrite, 0xa0, unsafe.Sizeof(drmModeCardRes{}))
	ioctlModeGetCrtc     = ioc(iocRead|iocWrite, 0xa1, unsafe.Sizeof(drmModeCrtc{}))
	ioctlModeGetPlaneRes = ioc(iocRead|iocWrite, 0xb5, unsafe.Sizeof(drmModeGetPlaneRes{}))
	ioctlModeGetPlane    = ioc(iocRead|iocWrite, 0xb6, unsafe.Sizeof(drmModeGetPlane{}))
	ioctlModeGetFB2      = ioc(iocRead|iocWrite, 0xce, unsafe.Sizeof(drmModeFBCmd2{}))
	ioctlPrimeHandleToFD = ioc(iocRead|iocWrite, 0x2d, unsafe.Sizeof(drmPrimeHandle{}))
)

const (
	// DRM_CLIENT_CAP_UNIVERSAL_PLANES:让 GETPLANERESOURCES 列出全部 plane。
	drmClientCapUniversalPlanes = 2

	// enum drm_vblank_seq_type
	drmVblankRelative = 0x1
	// CRTC 序号编码在 type 字段第 1-6 位(_DRM_VBLANK_HIGH_CRTC_MASK = 0x3e)。
	drmVblankHighCRTCShift = 1
	drmVblankHighCRTCMax   = 0x1f
)

// 以下结构体的 C 对应物见 /usr/include/drm/drm_mode.h 与 drm.h。

type drmSetClientCap struct {
	Capability uint64
	Value      uint64
}

type drmModeModeInfo struct {
	Clock      uint32 // 像素时钟,kHz
	HDisplay   uint16
	HSyncStart uint16
	HSyncEnd   uint16
	HTotal     uint16
	HSkew      uint16
	VDisplay   uint16
	VSyncStart uint16
	VSyncEnd   uint16
	VTotal     uint16
	VScan      uint16
	VRefresh   uint32 // 驱动四舍五入过的近似刷新率(Hz)
	Flags      uint32
	Type       uint32
	Name       [32]byte
}

type drmModeCardRes struct {
	FBIDPtr         uint64
	CRTCIDPtr       uint64
	ConnectorIDPtr  uint64
	EncoderIDPtr    uint64
	CountFBs        uint32
	CountCRTCs      uint32
	CountConnectors uint32
	CountEncoders   uint32
	MinWidth        uint32
	MaxWidth        uint32
	MinHeight       uint32
	MaxHeight       uint32
}

type drmModeCrtc struct {
	SetConnectorsPtr uint64
	CountConnectors  uint32
	CRTCID           uint32
	FBID             uint32
	X                uint32
	Y                uint32
	GammaSize        uint32
	ModeValid        uint32 // 非 0 表示该 CRTC 当前有生效的显示模式
	Mode             drmModeModeInfo
}

type drmModeGetPlaneRes struct {
	PlaneIDPtr  uint64
	CountPlanes uint32
}

type drmModeGetPlane struct {
	PlaneID          uint32
	CRTCID           uint32 // 当前挂接的 CRTC(0 = 未挂接)
	FBID             uint32 // 当前挂载的 framebuffer(0 = 无)
	PossibleCRTCs    uint32
	GammaSize        uint32
	CountFormatTypes uint32
	FormatTypePtr    uint64
}

// drmModeFBCmd2 对应 GETFB2 的入参/出参结构。
// GETFB2 每次都会返回全新的 GEM handle(见 drm.h 里 DRM_IOCTL_GEM_CLOSE 的注释),
// 用完必须逐个 GEM_CLOSE,否则会在内核里累积泄漏。
type drmModeFBCmd2 struct {
	FBID        uint32
	Width       uint32
	Height      uint32
	PixelFormat uint32
	Flags       uint32
	Handles     [4]uint32
	Pitches     [4]uint32
	Offsets     [4]uint32
	Modifier    [4]uint64
}

type drmGEMClose struct {
	Handle uint32
	Pad    uint32
}

// drmPrimeHandle 对应 struct drm_prime_handle(DRM_IOCTL_PRIME_HANDLE_TO_FD)。
type drmPrimeHandle struct {
	Handle uint32
	Flags  uint32
	FD     int32
}

// drmWaitVblank 对应 union drm_wait_vblank:请求布局 {type, sequence, signal}
// 与应答布局 {type, sequence, tval_sec, tval_usec} 共用一块 24 字节的联合体。
type drmWaitVblank struct {
	Type     uint32
	Sequence uint32
	TVSec    int64 // 应答:tval_sec(CLOCK_MONOTONIC,秒);请求时与 signal 同位,置 0
	TVUsec   int64 // 应答:tval_usec
}
