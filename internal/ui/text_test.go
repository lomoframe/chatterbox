//go:build linux && (amd64 || arm64)

package ui

import (
	"strings"
	"testing"
)

func TestWrap(t *testing.T) {
	tr, err := newTextRenderer(textPx)
	if err != nil {
		t.Fatalf("newTextRenderer: %v", err)
	}
	long := "这是一个很长的句子," + strings.Repeat("有很多很多内容,", 8) + "最后结束。"
	rows := tr.wrap("听到:"+long, 500)
	if len(rows) < 3 {
		t.Fatalf("折行数 %d,期望 >=3: %q", len(rows), rows)
	}
	for _, r := range rows {
		// 行首禁则允许行尾多挂一个标点(至多一个字宽)
		if w := tr.measure(r); w > 500+textPx*2 {
			t.Errorf("折行后仍超宽(%dpx): %q", w, r)
		}
		if rs := []rune(r); len(rs) > 0 && noLineStart(rs[0]) {
			t.Errorf("行首是标点: %q", r)
		}
	}
	if got := strings.Join(rows, ""); got != "听到:"+long {
		t.Errorf("折行后内容不一致")
	}
	// 单行短文本不拆
	if got := tr.wrap("听到:你好", 500); len(got) != 1 || got[0] != "听到:你好" {
		t.Errorf("短文本被拆: %q", got)
	}
}

func TestRaster(t *testing.T) {
	tr, err := newTextRenderer(textPx)
	if err != nil {
		t.Fatalf("newTextRenderer: %v", err)
	}
	w, h, mask := tr.raster("听到:你好")
	if w <= 0 || h <= 0 || len(mask) != w*h {
		t.Fatalf("raster 尺寸异常: %dx%d len=%d", w, h, len(mask))
	}
	ink := 0
	for _, b := range mask {
		if b > 0 {
			ink++
		}
	}
	if ink == 0 {
		t.Errorf("栅格化结果全空")
	}
}
