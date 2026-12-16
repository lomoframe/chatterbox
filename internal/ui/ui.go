//go:build linux && (amd64 || arm64)

// Package ui 是话痨的对话显示窗口(GLFW + OpenGL 3.3 core):滚屏显示 ASR
// 识别到的句子与回复文本。文字用内嵌中文字体子集(x/image)栅格化成纹理
// 绘制,不依赖系统字体。
package ui

import (
	"fmt"
	"image"
	"image/png"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/go-gl/glfw/v3.3/glfw"

	"chatterbox/internal/gl"
)

const (
	textPx  = 22  // 字号(px)
	padPx   = 20  // 窗口内边距
	lineGap = 10  // 行距
	maxRows = 200 // 最多保留的显示行(超出丢最旧并释放纹理)
)

// gl.go 没导出的 GL 常量
const (
	glRed = uint32(0x1903) // GL_RED
	glR8  = int32(0x8229)  // GL_R8
)

var (
	colHeard = [4]float32{0.62, 0.80, 1.00, 1.0} // 听到的(浅蓝)
	colReply = [4]float32{0.95, 0.95, 0.95, 1.0} // 回复(近白)
	colInfo  = [4]float32{0.55, 0.57, 0.62, 1.0} // 提示(灰)
	colBg    = [3]float32{0.086, 0.094, 0.114}
)

const vertexShader = `#version 330 core
layout(location = 0) in vec2 aPos;
layout(location = 1) in vec2 aUV;
uniform vec4 uScreen;
out vec2 vUV;
void main() {
    vec2 ndc = vec2(aPos.x / uScreen.x * 2.0 - 1.0, 1.0 - aPos.y / uScreen.y * 2.0);
    gl_Position = vec4(ndc, 0.0, 1.0);
    vUV = aUV;
}
`

const fragmentShader = `#version 330 core
in vec2 vUV;
uniform sampler2D uTex;
uniform vec4 uColor;
out vec4 o;
void main() {
    float a = texture(uTex, vUV).r;
    o = vec4(uColor.rgb, uColor.a * a);
}
`

type row struct {
	col    [4]float32
	w, h   int
	mask   []byte
	tex    uint32
	hasTex bool
}

// Window 是显示对话内容的桌面窗口。
type Window struct {
	win     *glfw.Window
	prog    gl.Program
	uScreen int32
	uColor  int32
	uTex    int32
	vao     uint32
	vbo     uint32
	texts   *textRenderer
	width   int // 帧缓冲像素(创建时确定,窗口不可缩放)
	height  int

	mu    sync.Mutex
	rows  []*row
	quits atomic.Bool

	shotMu   sync.Mutex
	shotPath string
}

// New 创建窗口(初始化 GLFW 与 OpenGL 3.3 core)。需在主线程调用。
func New(title string, width, height int) (*Window, error) {
	if width <= 0 {
		width = 960
	}
	if height <= 0 {
		height = 640
	}
	// GL 上下文绑定到调用线程:锁定 OS 线程,否则 goroutine 会被调度到别的线程
	// 上,GL 调用进 libGLdispatch 直接崩(zuma 同理)。
	runtime.LockOSThread()
	if err := glfw.Init(); err != nil {
		return nil, fmt.Errorf("glfw.Init: %w", err)
	}
	glfw.WindowHint(glfw.ContextVersionMajor, 3)
	glfw.WindowHint(glfw.ContextVersionMinor, 3)
	glfw.WindowHint(glfw.OpenGLProfile, glfw.OpenGLCoreProfile)
	glfw.WindowHint(glfw.OpenGLForwardCompatible, glfw.True)
	glfw.WindowHint(glfw.Samples, 0) // Frame 的 zink 默认帧缓冲 MSAA 会崩(同 zuma/govr)
	glfw.WindowHint(glfw.Resizable, glfw.False)
	win, err := glfw.CreateWindow(width, height, title, nil, nil)
	if err != nil {
		glfw.Terminate()
		return nil, fmt.Errorf("glfw.CreateWindow: %w", err)
	}
	win.MakeContextCurrent()
	glfw.SwapInterval(1)

	if err := gl.Init(); err != nil {
		win.Destroy()
		glfw.Terminate()
		return nil, err
	}
	prog, err := gl.NewProgram(vertexShader, fragmentShader)
	if err != nil {
		win.Destroy()
		glfw.Terminate()
		return nil, err
	}
	tr, err := newTextRenderer(textPx)
	if err != nil {
		prog.Delete()
		win.Destroy()
		glfw.Terminate()
		return nil, fmt.Errorf("加载内嵌字体: %w", err)
	}

	w := &Window{win: win, prog: prog, texts: tr}
	w.uScreen = prog.Loc("uScreen")
	w.uColor = prog.Loc("uColor")
	w.uTex = prog.Loc("uTex")
	w.vao = gl.GenVAO()
	w.vbo = gl.GenBuffer()
	gl.BindVAO(w.vao)
	gl.BindBuffer(gl.ArrayBuffer, w.vbo)
	gl.EnableAttrib(0)
	gl.AttribPtr(0, 2, gl.Float, false, 16, 0)
	gl.EnableAttrib(1)
	gl.AttribPtr(1, 2, gl.Float, false, 16, 8)
	gl.BindVAO(0)

	fbw, fbh := win.GetFramebufferSize()
	w.width, w.height = fbw, fbh

	win.SetKeyCallback(func(_ *glfw.Window, key glfw.Key, _ int, action glfw.Action, _ glfw.ModifierKey) {
		if key == glfw.KeyEscape && action == glfw.Press {
			win.SetShouldClose(true)
		}
	})
	return w, nil
}

// Append 追加一条对话内容(线程安全)。
// kind:"heard"(ASR 听到的,前缀"听到:")/"reply"(回复,前缀"回复:")/"info"(提示,灰字)。
func (w *Window) Append(kind, text string) {
	if text == "" {
		return
	}
	var (
		col    [4]float32
		prefix string
	)
	switch kind {
	case "heard":
		col, prefix = colHeard, "听到:"
	case "reply":
		col, prefix = colReply, "回复:"
	default:
		col = colInfo
	}
	maxW := w.width - 2*padPx
	if maxW < 120 {
		maxW = 120
	}
	wrapped := w.texts.wrap(prefix+text, maxW)
	rows := make([]*row, 0, len(wrapped))
	for _, ln := range wrapped {
		lw, lh, mask := w.texts.raster(ln)
		if lw <= 0 || lh <= 0 {
			continue
		}
		rows = append(rows, &row{col: col, w: lw, h: lh, mask: mask})
	}
	w.mu.Lock()
	w.rows = append(w.rows, rows...)
	w.mu.Unlock()
}

// Quit 请求退出主循环(线程安全,可从其它 goroutine 调用)。
func (w *Window) Quit() { w.quits.Store(true) }

// Shot 请求在下一帧绘制后把帧缓冲写成 PNG 文件(验证渲染用,线程安全)。
func (w *Window) Shot(path string) {
	w.shotMu.Lock()
	w.shotPath = path
	w.shotMu.Unlock()
}

// takeShot 在 GL 线程里把当前帧缓冲读出并写 PNG(GL 是自下而上,翻成自上而下)。
func (w *Window) takeShot() {
	w.shotMu.Lock()
	path := w.shotPath
	w.shotPath = ""
	w.shotMu.Unlock()
	if path == "" {
		return
	}
	fbw, fbh := w.win.GetFramebufferSize()
	if fbw <= 0 || fbh <= 0 {
		return
	}
	pix := make([]byte, fbw*fbh*4)
	gl.PixelStore(gl.PackAlignment, 1)
	gl.ReadPixels(0, 0, int32(fbw), int32(fbh), pix)
	rgba := image.NewRGBA(image.Rect(0, 0, fbw, fbh))
	for y := 0; y < fbh; y++ {
		src := (fbh - 1 - y) * fbw * 4
		dst := y * fbw * 4
		copy(rgba.Pix[dst:dst+fbw*4], pix[src:src+fbw*4])
	}
	for i := 3; i < len(rgba.Pix); i += 4 {
		rgba.Pix[i] = 255
	}
	f, err := os.Create(path)
	if err != nil {
		return
	}
	_ = png.Encode(f, rgba)
	_ = f.Close()
}

// Run 进入事件循环,直到窗口被关闭或调用 Quit。需在主线程调用。
func (w *Window) Run() error {
	for !w.win.ShouldClose() && !w.quits.Load() {
		glfw.WaitEventsTimeout(0.05)
		w.draw()
		w.takeShot()
		w.win.SwapBuffers()
	}
	return nil
}

// Destroy 释放 GL 资源与窗口(Run 返回后调用)。
func (w *Window) Destroy() {
	w.mu.Lock()
	for _, r := range w.rows {
		if r.hasTex {
			gl.DeleteTexture(r.tex)
		}
	}
	w.rows = nil
	w.mu.Unlock()
	gl.DeleteBuffer(w.vbo)
	gl.DeleteVAO(w.vao)
	w.prog.Delete()
	w.win.Destroy()
	glfw.Terminate()
}

func (w *Window) draw() {
	fbw, fbh := w.win.GetFramebufferSize()
	if fbw <= 0 || fbh <= 0 {
		return
	}
	gl.Viewport(0, 0, int32(fbw), int32(fbh))
	gl.ClearColor(colBg[0], colBg[1], colBg[2], 1)
	gl.Clear(gl.ColorBufferBit)
	gl.Enable(gl.Blend)
	gl.BlendFunc(gl.SrcAlpha, gl.OneMinusSrcAlpha)
	w.prog.Bind()
	w.prog.Vec4(w.uScreen, float32(fbw), float32(fbh), 0, 0)
	w.prog.Int(w.uTex, 0)
	gl.ActiveTexture(gl.Texture0)

	w.mu.Lock()
	defer w.mu.Unlock()
	// 超出行数上限:丢最旧(纹理在 GL 线程里删)
	for len(w.rows) > maxRows {
		r := w.rows[0]
		if r.hasTex {
			gl.DeleteTexture(r.tex)
		}
		w.rows = w.rows[1:]
	}
	// 从底部往上能放下多少行
	avail := fbh - 2*padPx
	total := 0
	start := len(w.rows)
	for i := len(w.rows) - 1; i >= 0; i-- {
		h := w.rows[i].h + lineGap
		if total+h > avail && start != len(w.rows) {
			break
		}
		total += h
		start = i
	}
	if start < len(w.rows) {
		total -= lineGap
	}
	y := fbh - padPx - total
	gl.BindVAO(w.vao)
	gl.BindBuffer(gl.ArrayBuffer, w.vbo)
	for i := start; i < len(w.rows); i++ {
		r := w.rows[i]
		if !r.hasTex {
			r.tex = w.uploadRow(r)
			r.hasTex = true
		}
		if r.tex != 0 {
			w.drawRow(r, padPx, y)
		}
		y += r.h + lineGap
	}
	gl.BindVAO(0)
}

func (w *Window) uploadRow(r *row) uint32 {
	tex := gl.GenTexture()
	gl.BindTexture(gl.Texture2D, tex)
	gl.PixelStore(gl.UnpackAlignment, 1)
	gl.TexImage2D(gl.Texture2D, glR8, int32(r.w), int32(r.h), glRed, gl.UnsignedByte, unsafe.Pointer(&r.mask[0]))
	gl.TexParamI(gl.Texture2D, gl.TextureMinFilter, int32(gl.Linear))
	gl.TexParamI(gl.Texture2D, gl.TextureMagFilter, int32(gl.Linear))
	gl.TexParamI(gl.Texture2D, gl.TextureWrapS, int32(gl.ClampToEdge))
	gl.TexParamI(gl.Texture2D, gl.TextureWrapT, int32(gl.ClampToEdge))
	return tex
}

func (w *Window) drawRow(r *row, x, y int) {
	x0, y0 := float32(x), float32(y)
	x1, y1 := float32(x+r.w), float32(y+r.h)
	verts := [...]float32{
		x0, y0, 0, 0,
		x1, y0, 1, 0,
		x1, y1, 1, 1,
		x0, y0, 0, 0,
		x1, y1, 1, 1,
		x0, y1, 0, 1,
	}
	raw := unsafe.Slice((*byte)(unsafe.Pointer(&verts[0])), len(verts)*4)
	gl.BufferData(gl.ArrayBuffer, raw, gl.DynamicDraw)
	gl.BindTexture(gl.Texture2D, r.tex)
	w.prog.Vec4(w.uColor, r.col[0], r.col[1], r.col[2], r.col[3])
	gl.DrawArrays(gl.Triangles, 0, 6)
}
