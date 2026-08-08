package main

import (
	_ "embed"
	"image/color"

	"fyne.io/fyne/v2"
	"fyne.io/fyne/v2/theme"
)

var (
	//go:embed fonts/NotoSansCJKsc-Regular.otf
	cjkRegularFontData []byte

	//go:embed fonts/NotoSansCJKsc-Bold.otf
	cjkBoldFontData []byte

	cjkRegularFont = fyne.NewStaticResource("NotoSansCJKsc-Regular.otf", cjkRegularFontData)
	cjkBoldFont    = fyne.NewStaticResource("NotoSansCJKsc-Bold.otf", cjkBoldFontData)
)

// chineseTheme keeps Fyne's colors, icons and sizes, but uses one font family
// for both Latin and Chinese glyphs so their baseline metrics stay consistent.
type chineseTheme struct {
	fyne.Theme
}

func newChineseTheme() fyne.Theme {
	return &chineseTheme{Theme: theme.DefaultTheme()}
}

func (t *chineseTheme) Font(style fyne.TextStyle) fyne.Resource {
	if style.Monospace || style.Symbol {
		return t.Theme.Font(style)
	}
	if style.Bold {
		return cjkBoldFont
	}
	return cjkRegularFont
}

// logTheme 仅用于只读日志框。Fyne 的禁用 Entry 默认使用浅灰色文字，
// 这里固定为白底黑字，确保日志在浅色和深色系统主题下都清晰可读。
type logTheme struct {
	fyne.Theme
}

func newLogTheme() fyne.Theme {
	return &logTheme{Theme: newChineseTheme()}
}

func (t *logTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	switch name {
	case theme.ColorNameDisabled, theme.ColorNameForeground:
		return color.NRGBA{A: 0xff}
	case theme.ColorNameInputBackground:
		return color.NRGBA{R: 0xff, G: 0xff, B: 0xff, A: 0xff}
	default:
		return t.Theme.Color(name, variant)
	}
}

// pinkButtonTheme 只覆盖同步按钮的主色，不影响页面其他控件。
type pinkButtonTheme struct {
	fyne.Theme
}

func newPinkButtonTheme() fyne.Theme {
	return &pinkButtonTheme{Theme: newChineseTheme()}
}

func (t *pinkButtonTheme) Color(name fyne.ThemeColorName, variant fyne.ThemeVariant) color.Color {
	if name == theme.ColorNamePrimary {
		return color.NRGBA{R: 0xff, G: 0x5c, B: 0xa8, A: 0xff}
	}
	return t.Theme.Color(name, variant)
}
