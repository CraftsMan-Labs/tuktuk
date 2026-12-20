package tui

import "strings"

type paintMode uint8

const (
	paintASCII paintMode = iota
	paintUnicode
	paintTrusted
)

type paintTheme uint8

const (
	paintColor paintTheme = iota
	paintAmber
	paintPlain
)

func (p *paintedRow) paint(s, style, padding string, mode paintMode, theme paintTheme) string {
	if theme == paintPlain {
		style = ""
	}
	if p.line != "" && p.text == s && p.style == style && p.mode == mode && p.theme == theme {
		return p.line
	}
	var line string
	if mode == paintTrusted {
		// Only the transcript renderer supplies trusted SGR, with a final reset.
		line = "  " + s
	} else {
		text := s
		if mode == paintASCII {
			text = printable(text)
		} else {
			text = chatSafe(text)
		}
		width := len(padding)
		if style == "" {
			line = "  " + fit(text, width)
		} else {
			color := style
			if theme == paintAmber {
				color = strings.ReplaceAll(style, "36", "33")
			}
			if style == "1;7" || style == "1;7;36" {
				// Reverse video needs a filled field; other styles need not paint
				// trailing spaces, which are visible to native text selection.
				text, columns := fitCells(text, width)
				line = "\x1b[" + color + "m  " + text + padding[:width-columns] + "  \x1b[0m"
			} else {
				line = "\x1b[" + color + "m  " + fit(text, width) + "\x1b[0m"
			}
		}
	}
	*p = paintedRow{text: s, style: style, line: line, mode: mode, theme: theme}
	return line
}
