//go:build gui && !freebsd && !netbsd && !openbsd

package gui

import (
	"math"

	"github.com/gogpu/ui/primitives"
)

type guiFontScale struct {
	scale float32
	texts []guiScaledText
}

type guiScaledText struct {
	widget   *primitives.TextWidget
	baseSize float32
}

func newGUIFontScale(scale float64) *guiFontScale {
	result := &guiFontScale{}
	result.SetScale(scale)
	return result
}

func (s *guiFontScale) Text(content string, baseSize float32) *primitives.TextWidget {
	return s.add(primitives.Text(content), baseSize)
}

func (s *guiFontScale) TextFn(content func() string, baseSize float32) *primitives.TextWidget {
	return s.add(primitives.TextFn(content), baseSize)
}

func (s *guiFontScale) add(text *primitives.TextWidget, baseSize float32) *primitives.TextWidget {
	s.texts = append(s.texts, guiScaledText{widget: text, baseSize: baseSize})
	text.FontSize(baseSize * s.scale)
	return text
}

func (s *guiFontScale) SetScale(scale float64) {
	if scale <= 0 {
		scale = 1
	}
	s.scale = float32(scale)
	for _, text := range s.texts {
		text.widget.FontSize(text.baseSize * s.scale)
	}
}

type guiLayout struct {
	mode        string
	columns     int
	sidebar     bool
	sidebarW    int
	fontScale   float64
	minWidthPx  int
	minHeightPx int
}

func calculateGUILayout(widthPx, heightPx int, dpi float64) guiLayout {
	if dpi <= 0 {
		dpi = 96
	}
	scale := dpi / 96
	layout := guiLayout{mode: "mobile", columns: 1, fontScale: scale}
	switch {
	case widthPx >= 3840:
		layout.mode, layout.columns, layout.sidebar, layout.sidebarW = "dashboard", 4, true, int(300*scale)
	case widthPx >= 2560:
		layout.mode, layout.columns, layout.sidebar, layout.sidebarW = "wide", 3, true, int(280*scale)
	case widthPx >= 1920:
		layout.mode, layout.columns, layout.sidebar, layout.sidebarW = "standard", 2, true, int(250*scale)
	case widthPx >= 1280:
		layout.mode, layout.sidebar, layout.sidebarW = "compact", true, int(200*scale)
	}
	layout.minWidthPx = int(800 * scale)
	layout.minHeightPx = int(600 * scale)
	return layout
}

func logicalWindowMinimum(layout guiLayout, dpi float64) (width, height int) {
	if dpi <= 0 {
		dpi = 96
	}
	scale := dpi / 96
	return int(math.Ceil(float64(layout.minWidthPx) / scale)), int(math.Ceil(float64(layout.minHeightPx) / scale))
}

func (layout guiLayout) workspaceDirection() primitives.Direction {
	if layout.columns >= 2 {
		return primitives.DirectionHorizontal
	}
	return primitives.DirectionVertical
}

func (layout guiLayout) contentDirection() primitives.Direction {
	if layout.columns >= 3 {
		return primitives.DirectionHorizontal
	}
	return primitives.DirectionVertical
}

func (layout guiLayout) commandDirection() primitives.Direction {
	if layout.columns >= 4 {
		return primitives.DirectionHorizontal
	}
	return primitives.DirectionVertical
}

func (layout guiLayout) paneCount() int {
	commandPanes := 1
	if layout.commandDirection() == primitives.DirectionHorizontal {
		commandPanes = 2
	}
	contentPanes := commandPanes
	if layout.contentDirection() == primitives.DirectionHorizontal {
		contentPanes++
	}
	if layout.workspaceDirection() == primitives.DirectionHorizontal {
		contentPanes++
	}
	return contentPanes
}
