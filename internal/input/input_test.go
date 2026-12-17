//go:build linux && (amd64 || arm64) && cgo

package input

import (
	"math"
	"os"
	"testing"
)

func TestCaptureAndClick(t *testing.T) {
	if os.Getenv("CHATTERBOX_X11_TEST") == "" {
		t.Skip("设置 CHATTERBOX_X11_TEST=1 且在有 X server(如 xvfb-run)时运行")
	}
	s, err := CaptureScreen()
	if err != nil {
		t.Fatalf("CaptureScreen: %v", err)
	}
	if s.Width <= 0 || s.Height <= 0 || len(s.Pix) != s.Width*s.Height*4 {
		t.Fatalf("截图尺寸异常: %dx%d len=%d", s.Width, s.Height, len(s.Pix))
	}
	if img := s.RGBA(); img.Bounds().Dx() != s.Width {
		t.Fatalf("RGBA bounds = %v", img.Bounds())
	}

	x, y := s.Width/2, s.Height/3
	beforeX, beforeY, _ := Pointer()
	t.Logf("screen %dx%d, pointer before (%d,%d), click (%d,%d)", s.Width, s.Height, beforeX, beforeY, x, y)
	if err := Click(x, y); err != nil {
		t.Fatalf("Click: %v", err)
	}
	px, py, err := Pointer()
	t.Logf("pointer after click: (%d,%d)", px, py)
	if err != nil {
		t.Fatalf("Pointer: %v", err)
	}
	if math.Abs(float64(px-x)) > 2 || math.Abs(float64(py-y)) > 2 {
		t.Errorf("点击后指针位置 = (%d,%d),期望 (%d,%d)", px, py, x, y)
	}
}
