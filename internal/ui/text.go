//go:build linux && (amd64 || arm64)

package ui

import (
	_ "embed"
	"image"
	"image/color"

	xfont "golang.org/x/image/font"
	"golang.org/x/image/font/opentype"
	"golang.org/x/image/math/fixed"
)

// 内嵌中文字体子集(思源黑体 Regular,GB2312 + ASCII + 常用标点,SIL OFL 1.1,
// 见 LICENSE-SourceHanSans.txt),不依赖系统字体。
//
//go:embed font.otf
var fontData []byte

// textRenderer 用内嵌字体把文本栅格化成 8 位覆盖率遮罩(每像素 1 字节)。
type textRenderer struct {
	face    xfont.Face
	ascent  int
	descent int
}

func newTextRenderer(px float64) (*textRenderer, error) {
	f, err := opentype.Parse(fontData)
	if err != nil {
		return nil, err
	}
	face, err := opentype.NewFace(f, &opentype.FaceOptions{
		Size:    px,
		DPI:     72,
		Hinting: xfont.HintingNone,
	})
	if err != nil {
		return nil, err
	}
	m := face.Metrics()
	a, d := m.Ascent.Ceil(), m.Descent.Ceil()
	if a <= 0 {
		a = int(px)
	}
	if d < 0 {
		d = 0
	}
	return &textRenderer{face: face, ascent: a, descent: d}, nil
}

func (tr *textRenderer) measure(s string) int {
	return xfont.MeasureString(tr.face, s).Ceil()
}

// raster 把一行文本栅格化:返回宽、高与覆盖率遮罩。
func (tr *textRenderer) raster(s string) (int, int, []byte) {
	w := tr.measure(s)
	h := tr.ascent + tr.descent
	if w <= 0 || h <= 0 {
		return 0, 0, nil
	}
	m := image.NewAlpha(image.Rect(0, 0, w, h))
	d := xfont.Drawer{
		Dst:  m,
		Src:  image.NewUniform(color.Alpha{A: 0xff}),
		Face: tr.face,
		Dot:  fixed.P(0, tr.ascent),
	}
	d.DrawString(s)
	return w, h, m.Pix
}

// noLineStart 是行首禁则的标点:这些标点不另起一行(允许行尾多伸出一个标点)。
func noLineStart(r rune) bool {
	switch r {
	case '，', '。', '、', '；', '：', '！', '？', '）', '”', '’', '》', '」', '』', '】', '…',
		'.', ',', '!', '?', ';', ':', ')', ']':
		return true
	}
	return false
}

// wrap 按像素宽 maxW 折行(按 rune 贪心)。
func (tr *textRenderer) wrap(s string, maxW int) []string {
	var (
		rows []string
		cur  []rune
	)
	for _, r := range s {
		cur = append(cur, r)
		if len(cur) > 1 && tr.measure(string(cur)) > maxW {
			if noLineStart(r) {
				continue // 标点挂在行尾
			}
			rows = append(rows, string(cur[:len(cur)-1]))
			cur = cur[:0]
			cur = append(cur, r)
		}
	}
	if len(cur) > 0 {
		rows = append(rows, string(cur))
	}
	return rows
}
