//go:build linux && (amd64 || arm64) && cgo

// Package input 提供 X11 屏幕捕获与鼠标点击(XTest)。
//
// 用于通用界面操作:先抓取当前 X11 屏幕让模型定位元素,再用 XTest 注入真实
// 鼠标点击。libXtst 用 dlopen 在运行时加载(交叉编译 sysroot 里没有该库时也能
// 构建),优先系统库,其次 ~/.local/lib/chatterbox/libXtst.so.6。
package input

/*
#cgo LDFLAGS: -lX11
#include <X11/Xlib.h>
#include <X11/Xutil.h>
#include <dlfcn.h>
#include <stdio.h>
#include <stdlib.h>
#include <unistd.h>

typedef int (*xtest_motion_fn)(Display*, int, int, int, unsigned long);
typedef int (*xtest_button_fn)(Display*, unsigned int, int, unsigned long);
typedef int (*xtest_query_fn)(Display*, int*, int*, int*, int*);

static void* xtst_handle = NULL;
static xtest_motion_fn xtest_motion = NULL;
static xtest_button_fn xtest_button = NULL;
static xtest_query_fn xtest_query = NULL;

static int cb_load_xtst(void) {
	if (xtest_motion != NULL && xtest_button != NULL) {
		return 0;
	}
	void* h = dlopen("libXtst.so.6", RTLD_LAZY | RTLD_LOCAL);
	if (!h) h = dlopen("libXtst.so", RTLD_LAZY | RTLD_LOCAL);
	if (!h) {
		const char* home = getenv("HOME");
		if (home) {
			char path[512];
			snprintf(path, sizeof(path), "%s/.local/lib/chatterbox/libXtst.so.6", home);
			h = dlopen(path, RTLD_LAZY | RTLD_LOCAL);
		}
	}
	if (!h) return -1;
	xtest_motion = (xtest_motion_fn)dlsym(h, "XTestFakeMotionEvent");
	xtest_button = (xtest_button_fn)dlsym(h, "XTestFakeButtonEvent");
	xtest_query = (xtest_query_fn)dlsym(h, "XTestQueryExtension");
	if (!xtest_motion || !xtest_button || !xtest_query) {
		dlclose(h);
		xtest_motion = NULL;
		xtest_button = NULL;
		xtest_query = NULL;
		return -1;
	}
	xtst_handle = h;
	return 0;
}

static void cb_mask_info(unsigned long mask, int* shift, int* bits) {
	*shift = 0;
	*bits = 0;
	if (!mask) return;
	while ((mask & 1UL) == 0) { mask >>= 1; (*shift)++; }
	while (mask & 1UL) { (*bits)++; mask >>= 1; }
}

static unsigned char cb_scale_channel(unsigned long v, int bits) {
	if (bits <= 0) return 0;
	if (bits >= 8) return (unsigned char)(v >> (bits - 8));
	unsigned long max = (1UL << bits) - 1;
	return (unsigned char)(v * 255UL / max);
}

// cb_capture_screen 把 X11 root window 抓成 RGBA8;返回 0 成功,输出缓冲由
// cb_free 释放。错误码:1 打开 display 失败,2 查窗口属性失败,3 XGetImage 失败,
// 4 像素格式不支持。
static int cb_capture_screen(unsigned char** out, int* outw, int* outh) {
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	Window root = DefaultRootWindow(d);
	XWindowAttributes attr;
	if (!XGetWindowAttributes(d, root, &attr)) {
		XCloseDisplay(d);
		return 2;
	}
	XImage* img = XGetImage(d, root, 0, 0, attr.width, attr.height, AllPlanes, ZPixmap);
	if (!img) {
		XCloseDisplay(d);
		return 3;
	}
	int w = img->width;
	int h = img->height;
	unsigned char* pix = (unsigned char*)malloc((size_t)w * h * 4);
	if (!pix) {
		XDestroyImage(img);
		XCloseDisplay(d);
		return 4;
	}
	int rs, rb, gs, gb, bs, bb;
	cb_mask_info(img->red_mask, &rs, &rb);
	cb_mask_info(img->green_mask, &gs, &gb);
	cb_mask_info(img->blue_mask, &bs, &bb);
	if (rb == 0 || gb == 0 || bb == 0) {
		free(pix);
		XDestroyImage(img);
		XCloseDisplay(d);
		return 4;
	}
	for (int y = 0; y < h; y++) {
		for (int x = 0; x < w; x++) {
			unsigned long p = XGetPixel(img, x, y);
			size_t i = ((size_t)y * w + x) * 4;
			pix[i+0] = cb_scale_channel((p & img->red_mask) >> rs, rb);
			pix[i+1] = cb_scale_channel((p & img->green_mask) >> gs, gb);
			pix[i+2] = cb_scale_channel((p & img->blue_mask) >> bs, bb);
			pix[i+3] = 255;
		}
	}
	XDestroyImage(img);
	XCloseDisplay(d);
	*out = pix;
	*outw = w;
	*outh = h;
	return 0;
}

static void cb_free(void* p) { free(p); }

// cb_click 在 root window 坐标 (x,y) 移动鼠标并单击左键。
// 返回 0 成功;1 打开 display 失败;2 libXtst 不可用;3 XTest 扩展不可用;
// 4 注入事件失败。
static int cb_click(int x, int y) {
	if (cb_load_xtst() != 0) return 2;
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	int ev_base = 0, err_base = 0, major = 0, minor = 0;
	if (!xtest_query(d, &ev_base, &err_base, &major, &minor)) {
		XCloseDisplay(d);
		return 3;
	}
	int mr = xtest_motion(d, DefaultScreen(d), x, y, 0);
	if (!mr) {
		XCloseDisplay(d);
		return 4;
	}
	XSync(d, False);
	usleep(15000);
	if (!xtest_button(d, 1, True, 0)) {
		XCloseDisplay(d);
		return 4;
	}
	XSync(d, False);
	usleep(15000);
	if (!xtest_button(d, 1, False, 0)) {
		XCloseDisplay(d);
		return 4;
	}
	XSync(d, False);
	usleep(20000);
	XCloseDisplay(d);
	return 0;
}

// cb_pointer 查询当前鼠标指针位置。
static int cb_pointer(int* outx, int* outy) {
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	Window root = DefaultRootWindow(d);
	Window rr, cr;
	int rx, ry, wx, wy;
	unsigned int mask;
	if (!XQueryPointer(d, root, &rr, &cr, &rx, &ry, &wx, &wy, &mask)) {
		XCloseDisplay(d);
		return 2;
	}
	*outx = rx;
	*outy = ry;
	XCloseDisplay(d);
	return 0;
}
*/
import "C"

import (
	"fmt"
	"image"
	"sync"
	"unsafe"
)

var initOnce sync.Once

// Screen 是一张 X11 屏幕截图(RGBA8)。
type Screen struct {
	Width  int
	Height int
	Pix    []byte
}

// CaptureScreen 抓取 X11 root window(DISPLAY 环境变量指向的显示)。
func CaptureScreen() (*Screen, error) {
	initOnce.Do(func() { C.XInitThreads() })
	var (
		out  *C.uchar
		w, h C.int
	)
	code := int(C.cb_capture_screen(&out, &w, &h))
	if code != 0 {
		return nil, fmt.Errorf("X11 抓屏失败:%s", captureErr(code))
	}
	defer C.cb_free(unsafe.Pointer(out))
	n := int(w) * int(h) * 4
	pix := C.GoBytes(unsafe.Pointer(out), C.int(n))
	return &Screen{Width: int(w), Height: int(h), Pix: pix}, nil
}

func captureErr(code int) string {
	switch code {
	case 1:
		return "无法打开 X display(检查 DISPLAY 环境变量)"
	case 2:
		return "XGetWindowAttributes 失败"
	case 3:
		return "XGetImage 失败"
	case 4:
		return "不支持的像素格式或内存不足"
	}
	return fmt.Sprintf("错误码 %d", code)
}

// RGBA 返回标准库 image.Image。
func (s *Screen) RGBA() *image.RGBA {
	return &image.RGBA{Pix: s.Pix, Stride: s.Width * 4, Rect: image.Rect(0, 0, s.Width, s.Height)}
}

// Click 在 X11 屏幕坐标 (x,y) 单击鼠标左键。
func Click(x, y int) error {
	initOnce.Do(func() { C.XInitThreads() })
	code := int(C.cb_click(C.int(x), C.int(y)))
	if code == 0 {
		return nil
	}
	return fmt.Errorf("XTest 点击失败:%s", clickErr(code))
}

func clickErr(code int) string {
	switch code {
	case 1:
		return "无法打开 X display(检查 DISPLAY 环境变量)"
	case 2:
		return "无法加载 libXtst(需要 libXtst.so.6)"
	case 3:
		return "X server 不支持 XTest 扩展"
	case 4:
		return "注入鼠标事件失败"
	}
	return fmt.Sprintf("错误码 %d", code)
}

// Pointer 返回当前鼠标指针的 root window 坐标(调试/测试用)。
func Pointer() (int, int, error) {
	initOnce.Do(func() { C.XInitThreads() })
	var x, y C.int
	code := int(C.cb_pointer(&x, &y))
	if code != 0 {
		return 0, 0, fmt.Errorf("查询鼠标位置失败(错误码 %d)", code)
	}
	return int(x), int(y), nil
}
