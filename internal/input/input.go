//go:build linux && (amd64 || arm64) && cgo

// Package input 提供 X11 截图与鼠标点击(XTest)。
//
// 用于通用界面操作:抓取当前前台 X11 窗口(Chrome/2D 应用)让模型定位元素,
// 再用 XTest 注入真实鼠标点击。SteamVR/gamescope 的 root window 上没有合成像素、
// XGetImage(root) 也可能 BadMatch,所以优先抓顶层窗口而不是 root。
// libXtst 用 dlopen 在运行时加载(交叉编译 sysroot 里没有该库时也能构建),
// 优先系统库,其次 ~/.local/lib/chatterbox/libXtst.so.6。
package input

/*
#cgo LDFLAGS: -lX11
#include <X11/Xlib.h>
#include <X11/Xutil.h>
#include <dlfcn.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

typedef int (*xtest_motion_fn)(Display*, int, int, int, unsigned long);
typedef int (*xtest_button_fn)(Display*, unsigned int, int, unsigned long);
typedef int (*xtest_key_fn)(Display*, unsigned int, int, unsigned long);
typedef int (*xtest_query_fn)(Display*, int*, int*, int*, int*);

static void* xtst_handle = NULL;
static xtest_motion_fn xtest_motion = NULL;
static xtest_button_fn xtest_button = NULL;
static xtest_key_fn xtest_key = NULL;
static xtest_query_fn xtest_query = NULL;
static volatile int cb_xerr_code = 0;

static int cb_xerr_handler(Display* d, XErrorEvent* e) {
	(void)d;
	cb_xerr_code = e->error_code;
	return 0;
}

static int cb_load_xtst(void) {
	if (xtest_motion != NULL && xtest_button != NULL && xtest_key != NULL) {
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
	xtest_key = (xtest_key_fn)dlsym(h, "XTestFakeKeyEvent");
	xtest_query = (xtest_query_fn)dlsym(h, "XTestQueryExtension");
	if (!xtest_motion || !xtest_button || !xtest_key || !xtest_query) {
		dlclose(h);
		xtest_motion = NULL;
		xtest_button = NULL;
		xtest_key = NULL;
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

// cb_active_window 取 _NET_ACTIVE_WINDOW,没有则用输入焦点所在顶层窗口。
static Window cb_active_window(Display* d, Window root) {
	Atom prop = XInternAtom(d, "_NET_ACTIVE_WINDOW", True);
	if (prop != None) {
		Atom actual = None;
		int format = 0;
		unsigned long n = 0, after = 0;
		unsigned char* data = NULL;
		if (XGetWindowProperty(d, root, prop, 0, 1, False, AnyPropertyType,
				&actual, &format, &n, &after, &data) == Success && data) {
			Window w = 0;
			if (format == 32 && n >= 1) w = (Window)(*(unsigned long*)data);
			XFree(data);
			if (w != 0 && w != root) return w;
		}
	}
	Window focus = 0;
	int revert = 0;
	XGetInputFocus(d, &focus, &revert);
	if (focus == None || focus == PointerRoot || focus == root) return 0;
	Window w = focus;
	for (int i = 0; i < 32; i++) {
		Window r, p, *ch = NULL;
		unsigned int n = 0;
		if (!XQueryTree(d, w, &r, &p, &ch, &n)) return 0;
		if (ch) XFree(ch);
		if (p == root) return w;
		if (p == 0) return 0;
		w = p;
	}
	return 0;
}

static int cb_abs_xy(Display* d, Window root, Window w, int* ax, int* ay) {
	Window child = 0;
	int rx = 0, ry = 0;
	if (!XTranslateCoordinates(d, w, root, 0, 0, &rx, &ry, &child)) return -1;
	*ax = rx;
	*ay = ry;
	return 0;
}

// cb_try_capture 抓一个窗口;require_nonzero=1 时跳过全黑窗口(GPU 直绘窗口
// 在 X11 里读出来是黑的)。
static int cb_try_capture(Display* d, Window root, Window w, int require_nonzero,
		unsigned char** out, int* outw, int* outh, int* outx, int* outy) {
	XWindowAttributes attr;
	if (!XGetWindowAttributes(d, w, &attr)) return 0;
	if (attr.map_state != IsViewable || attr.width < 8 || attr.height < 8) return 0;
	cb_xerr_code = 0;
	XImage* img = XGetImage(d, w, 0, 0, attr.width, attr.height, AllPlanes, ZPixmap);
	XSync(d, False);
	if (!img || cb_xerr_code != 0) {
		if (img) XDestroyImage(img);
		return 0;
	}
	int wd = img->width;
	int ht = img->height;
	size_t npx = (size_t)wd * (size_t)ht;
	unsigned char* pix = (unsigned char*)malloc(npx * 4);
	if (!pix) {
		XDestroyImage(img);
		return 0;
	}
	int rs, rb, gs, gb, bs, bb;
	cb_mask_info(img->red_mask, &rs, &rb);
	cb_mask_info(img->green_mask, &gs, &gb);
	cb_mask_info(img->blue_mask, &bs, &bb);
	if (rb == 0 || gb == 0 || bb == 0) {
		free(pix);
		XDestroyImage(img);
		return 0;
	}
	size_t nonzero = 0;
	for (int y = 0; y < ht; y++) {
		for (int x = 0; x < wd; x++) {
			unsigned long p = XGetPixel(img, x, y);
			size_t i = ((size_t)y * (size_t)wd + (size_t)x) * 4;
			unsigned char r = cb_scale_channel((p & img->red_mask) >> rs, rb);
			unsigned char g = cb_scale_channel((p & img->green_mask) >> gs, gb);
			unsigned char b = cb_scale_channel((p & img->blue_mask) >> bs, bb);
			pix[i+0] = r;
			pix[i+1] = g;
			pix[i+2] = b;
			pix[i+3] = 255;
			if (r || g || b) nonzero++;
		}
	}
	XDestroyImage(img);
	if (require_nonzero && nonzero == 0) {
		free(pix);
		return 0;
	}
	int ax = 0, ay = 0;
	if (cb_abs_xy(d, root, w, &ax, &ay) != 0) {
		free(pix);
		return 0;
	}
	*out = pix;
	*outw = wd;
	*outh = ht;
	*outx = ax;
	*outy = ay;
	return 1;
}

// cb_capture_foreground 抓当前前台窗口(优先 active window,其次按面积从大到小
// 的其他顶层窗口),都不可用时退回抓 root。输出缓冲由 cb_free 释放。
static int cb_capture_foreground(unsigned char** out, int* outw, int* outh, int* outx, int* outy) {
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	XSetErrorHandler(cb_xerr_handler);
	Window root = DefaultRootWindow(d);

	Window active = cb_active_window(d, root);
	Window rroot = 0, rparent = 0, *children = NULL;
	unsigned int nchildren = 0;
	XQueryTree(d, root, &rroot, &rparent, &children, &nchildren);

	if (active != 0) {
		if (cb_try_capture(d, root, active, 1, out, outw, outh, outx, outy)) {
			if (children) XFree(children);
			XCloseDisplay(d);
			return 0;
		}
	}
	// 其余顶层窗口按面积降序尝试
	for (;;) {
		Window best = 0;
		long bestArea = -1;
		for (unsigned int i = 0; i < nchildren; i++) {
			Window w = children[i];
			if (w == active) continue;
			XWindowAttributes a;
			if (!XGetWindowAttributes(d, w, &a)) continue;
			if (a.map_state != IsViewable || a.width < 8 || a.height < 8) continue;
			long area = (long)a.width * (long)a.height;
			if (area > bestArea) {
				bestArea = area;
				best = w;
			}
		}
		if (best == 0) break;
		if (cb_try_capture(d, root, best, 1, out, outw, outh, outx, outy)) {
			if (children) XFree(children);
			XCloseDisplay(d);
			return 0;
		}
		// 移出已尝试窗口
		for (unsigned int i = 0; i < nchildren; i++) {
			if (children[i] == best) {
				children[i] = children[nchildren-1];
				nchildren--;
				break;
			}
		}
	}
	if (children) XFree(children);

	// 兜底抓 root(桌面 X11/Xvfb 可用;Frame 上可能 BadMatch 或全黑)
	if (cb_try_capture(d, root, root, 0, out, outw, outh, outx, outy)) {
		XCloseDisplay(d);
		return 0;
	}
	XCloseDisplay(d);
	return 3;
}

static void cb_free(void* p) { free(p); }

// cb_active_window_info 查询当前前台窗口的 id / pid / 标题 / WM_CLASS。
// 返回 0 成功;1 打开 display 失败;2 没有前台窗口。
static int cb_active_window_info(unsigned long* out_id, int* out_pid,
		char* title, int title_sz, char* cls, int cls_sz) {
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	XSetErrorHandler(cb_xerr_handler);
	Window root = DefaultRootWindow(d);
	Window w = cb_active_window(d, root);
	if (!w) {
		XCloseDisplay(d);
		return 2;
	}
	*out_id = (unsigned long)w;
	*out_pid = 0;
	if (title && title_sz > 0) title[0] = 0;
	if (cls && cls_sz > 0) cls[0] = 0;

	Atom pid_atom = XInternAtom(d, "_NET_WM_PID", True);
	if (pid_atom != None) {
		Atom actual = None;
		int format = 0;
		unsigned long n = 0, after = 0;
		unsigned char* data = NULL;
		if (XGetWindowProperty(d, w, pid_atom, 0, 1, False, AnyPropertyType,
				&actual, &format, &n, &after, &data) == Success && data) {
			if (format == 32 && n >= 1) *out_pid = (int)(*(unsigned long*)data);
			XFree(data);
		}
	}
	if (title && title_sz > 0) {
		char* name = NULL;
		if (XFetchName(d, w, &name) && name) {
			snprintf(title, (size_t)title_sz, "%s", name);
			XFree(name);
		}
	}
	if (cls && cls_sz > 0) {
		XClassHint ch;
		memset(&ch, 0, sizeof(ch));
		if (XGetClassHint(d, w, &ch)) {
			if (ch.res_class) snprintf(cls, (size_t)cls_sz, "%s", ch.res_class);
			else if (ch.res_name) snprintf(cls, (size_t)cls_sz, "%s", ch.res_name);
			if (ch.res_name) XFree(ch.res_name);
			if (ch.res_class) XFree(ch.res_class);
		}
	}
	XCloseDisplay(d);
	return 0;
}

// cb_close_window 给窗口发 WM_DELETE_WINDOW(标准“关闭窗口”请求)。
static int cb_close_window(unsigned long wid) {
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	XSetErrorHandler(cb_xerr_handler);
	Window w = (Window)wid;
	XWindowAttributes attr;
	if (!XGetWindowAttributes(d, w, &attr)) {
		XCloseDisplay(d);
		return 2;
	}
	Atom wm_protocols = XInternAtom(d, "WM_PROTOCOLS", False);
	Atom wm_delete = XInternAtom(d, "WM_DELETE_WINDOW", False);
	XEvent ev;
	memset(&ev, 0, sizeof(ev));
	ev.xclient.type = ClientMessage;
	ev.xclient.window = w;
	ev.xclient.message_type = wm_protocols;
	ev.xclient.format = 32;
	ev.xclient.data.l[0] = (long)wm_delete;
	ev.xclient.data.l[1] = CurrentTime;
	Status st = XSendEvent(d, w, False, NoEventMask, &ev);
	XFlush(d);
	XSync(d, False);
	XCloseDisplay(d);
	return st ? 0 : 3;
}

// cb_window_exists 检查窗口是否还存在且可见。
static int cb_window_exists(unsigned long wid) {
	Display* d = XOpenDisplay(NULL);
	if (!d) return 0;
	XSetErrorHandler(cb_xerr_handler);
	XWindowAttributes attr;
	int ok = XGetWindowAttributes(d, (Window)wid, &attr) && attr.map_state == IsViewable;
	XCloseDisplay(d);
	return ok;
}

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
	if (!xtest_motion(d, DefaultScreen(d), x, y, 0)) {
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

// cb_type_runes 通过临时改键位映射 + XTest 注入 Unicode 文本。
// 返回 0 成功;1 打开 display 失败;2 libXtst 不可用;3 找不到可用键码;
// 4 注入失败。
static int cb_type_runes(const unsigned int* cps, int n) {
	if (cb_load_xtst() != 0) return 2;
	Display* d = XOpenDisplay(NULL);
	if (!d) return 1;
	XSetErrorHandler(cb_xerr_handler);
	int min_kc = 0, max_kc = 0;
	XDisplayKeycodes(d, &min_kc, &max_kc);
	if (max_kc <= min_kc) {
		XCloseDisplay(d);
		return 3;
	}
	int per = 0;
	KeySym* map = XGetKeyboardMapping(d, (KeyCode)min_kc, max_kc - min_kc + 1, &per);
	if (!map || per <= 0) {
		if (map) XFree(map);
		XCloseDisplay(d);
		return 3;
	}
	int chosen = -1;
	for (int kc = max_kc; kc >= min_kc; kc--) {
		if (map[(size_t)(kc - min_kc) * (size_t)per] == NoSymbol) {
			chosen = kc;
			break;
		}
	}
	if (chosen < 0) chosen = max_kc;
	KeySym* old = (KeySym*)malloc((size_t)per * sizeof(KeySym));
	KeySym* row = (KeySym*)malloc((size_t)per * sizeof(KeySym));
	if (!old || !row) {
		if (old) free(old);
		if (row) free(row);
		XFree(map);
		XCloseDisplay(d);
		return 4;
	}
	memcpy(old, &map[(size_t)(chosen - min_kc) * (size_t)per], (size_t)per * sizeof(KeySym));
	XFree(map);
	KeySym return_sym = XStringToKeysym("Return");
	KeySym tab_sym = XStringToKeysym("Tab");
	KeyCode shift_kc = XKeysymToKeycode(d, XStringToKeysym("Shift_L"));
	for (int i = 0; i < n; i++) {
		unsigned int cp = cps[i];
		// 大写字母用物理键位 + Shift,避免部分 toolkit 把映射键位归一成小写
		if (cp >= 'A' && cp <= 'Z' && shift_kc != 0) {
			KeyCode lk = XKeysymToKeycode(d, (KeySym)(cp + ('a' - 'A')));
			if (lk != 0) {
				xtest_key(d, (unsigned int)shift_kc, True, 0);
				XSync(d, False);
				usleep(2000);
				xtest_key(d, (unsigned int)lk, True, 0);
				XSync(d, False);
				usleep(2000);
				xtest_key(d, (unsigned int)lk, False, 0);
				XSync(d, False);
				usleep(1500);
				xtest_key(d, (unsigned int)shift_kc, False, 0);
				XSync(d, False);
				usleep(1500);
				continue;
			}
		}
		KeySym ks;
		if (cp == '\n' || cp == '\r') ks = return_sym;
		else if (cp == '\t') ks = tab_sym;
		else if (cp < 0x20) continue;
		else if (cp < 0x100) ks = (KeySym)cp;
		else ks = (KeySym)(0x01000000UL + (unsigned long)cp);
		for (int j = 0; j < per; j++) row[j] = NoSymbol;
		row[0] = ks;
		XChangeKeyboardMapping(d, chosen, per, row, 1);
		XSync(d, False);
		usleep(30000);
		if (!xtest_key(d, (unsigned int)chosen, True, 0)) {
			free(old); free(row); XCloseDisplay(d); return 4;
		}
		XSync(d, False);
		usleep(5000);
		if (!xtest_key(d, (unsigned int)chosen, False, 0)) {
			free(old); free(row); XCloseDisplay(d); return 4;
		}
		XSync(d, False);
		usleep(8000);
	}
	XChangeKeyboardMapping(d, chosen, per, old, 1);
	XSync(d, False);
	free(old);
	free(row);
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

// Screen 是一张 X11 窗口截图(RGBA8)及其在 root 中的位置。
type Screen struct {
	Width  int
	Height int
	X, Y   int    // 窗口左上角在 root 坐标里的偏移
	Pix    []byte // RGBA8
}

// CaptureScreen 抓取当前前台 X11 窗口(优先 active window,否则按面积选顶层窗口,
// 最后退回 root window,例如 Xvfb 测试环境)。DISPLAY 环境变量决定连接哪个显示。
func CaptureScreen() (*Screen, error) {
	initOnce.Do(func() { C.XInitThreads() })
	var (
		out          *C.uchar
		w, h, ox, oy C.int
	)
	code := int(C.cb_capture_foreground(&out, &w, &h, &ox, &oy))
	if code != 0 {
		return nil, fmt.Errorf("X11 抓屏失败:%s", captureErr(code))
	}
	defer C.cb_free(unsafe.Pointer(out))
	n := int(w) * int(h) * 4
	pix := C.GoBytes(unsafe.Pointer(out), C.int(n))
	return &Screen{Width: int(w), Height: int(h), X: int(ox), Y: int(oy), Pix: pix}, nil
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

// Click 在 X11 root 坐标 (x,y) 单击鼠标左键。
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

// WindowInfo 是 X11 前台窗口的信息。
type WindowInfo struct {
	ID    uint64
	PID   int
	Title string
	Class string
}

// TypeText 向当前聚焦的 X11 窗口注入文本(支持 Unicode,包含换行/Tab)。
func TypeText(text string) error {
	if text == "" {
		return nil
	}
	initOnce.Do(func() { C.XInitThreads() })
	runes := []rune(text)
	cps := make([]C.uint, 0, len(runes))
	for _, r := range runes {
		cps = append(cps, C.uint(r))
	}
	code := int(C.cb_type_runes(&cps[0], C.int(len(cps))))
	if code == 0 {
		return nil
	}
	switch code {
	case 1:
		return fmt.Errorf("无法打开 X display(检查 DISPLAY 环境变量)")
	case 2:
		return fmt.Errorf("无法加载 libXtst(需要 libXtst.so.6)")
	case 3:
		return fmt.Errorf("没有可用键码(X11 keyboard mapping 异常)")
	case 4:
		return fmt.Errorf("注入键盘事件失败")
	}
	return fmt.Errorf("输入文字失败(错误码 %d)", code)
}

// ActiveWindow 查询当前前台 X11 窗口的信息。
func ActiveWindow() (WindowInfo, error) {
	initOnce.Do(func() { C.XInitThreads() })
	var (
		id                 C.ulong
		pid                C.int
		titleBuf, classBuf [512]C.char
	)
	code := int(C.cb_active_window_info(&id, &pid, &titleBuf[0], C.int(len(titleBuf)), &classBuf[0], C.int(len(classBuf))))
	if code != 0 {
		if code == 1 {
			return WindowInfo{}, fmt.Errorf("无法打开 X display(检查 DISPLAY 环境变量)")
		}
		return WindowInfo{}, fmt.Errorf("没有找到前台 X11 窗口")
	}
	return WindowInfo{
		ID:    uint64(id),
		PID:   int(pid),
		Title: C.GoString(&titleBuf[0]),
		Class: C.GoString(&classBuf[0]),
	}, nil
}

// CloseWindow 给指定 X11 窗口发送 WM_DELETE_WINDOW 标准关闭请求。
func CloseWindow(id uint64) error {
	initOnce.Do(func() { C.XInitThreads() })
	code := int(C.cb_close_window(C.ulong(id)))
	if code != 0 {
		switch code {
		case 1:
			return fmt.Errorf("无法打开 X display")
		case 2:
			return fmt.Errorf("窗口已经不存在")
		case 3:
			return fmt.Errorf("发送 WM_DELETE_WINDOW 失败")
		}
		return fmt.Errorf("关闭窗口失败(错误码 %d)", code)
	}
	return nil
}

// WindowExists 返回 X11 窗口是否仍然存在且可见。
func WindowExists(id uint64) bool {
	initOnce.Do(func() { C.XInitThreads() })
	return C.cb_window_exists(C.ulong(id)) != 0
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
