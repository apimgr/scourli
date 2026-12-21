// Package banner renders the shared startup banner used by project binaries.
package banner

import (
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"github.com/apimgr/scourli/src/common/display"
	"github.com/apimgr/scourli/src/common/terminal"
	"github.com/apimgr/scourli/src/logging"
	"github.com/mattn/go-runewidth"
)

// Line is one semantic startup-banner line and its optional terminal icon.
type Line struct {
	Icon   string
	Plain  string
	Fancy  string
	NoWrap bool
}

// Banner contains the ordered lines displayed by the shared startup renderer.
type Banner struct {
	Lines   []Line
	Groups  [][]Line
	AppName string
	URLs    []string
	Micro   string
	After   []string
}

// BannerRenderOptions controls terminal capabilities for Render.
type BannerRenderOptions struct {
	Width    int
	TTY      bool
	Plain    bool
	Color    bool
	Emoji    bool
	TermDumb bool
}

// Render returns one complete banner write, including its final newline.
func Render(b Banner, options BannerRenderOptions) string {
	if options.Width < 1 {
		options.Width = 80
	}
	plain := options.Plain || !options.TTY || !options.Emoji || options.TermDumb || os.Getenv("NO_COLOR") != ""
	semanticLines := b.Lines
	groupEnds := make(map[int]bool)
	if len(b.Groups) > 0 {
		semanticLines = nil
		for _, group := range b.Groups {
			semanticLines = append(semanticLines, group...)
			if len(semanticLines) > 0 {
				groupEnds[len(semanticLines)] = true
			}
		}
		b.Lines = semanticLines
	}
	lines := make([]string, 0, len(semanticLines))
	wrappedLines := make([]string, 0, len(semanticLines))
	for _, line := range semanticLines {
		text := line.Plain
		if !plain && line.Fancy != "" {
			text = line.Fancy
		} else if !plain && line.Icon != "" {
			text = line.Icon + " " + text
		}
		if options.Color && options.TTY && (os.Getenv("NO_COLOR") == "" && (!options.TermDumb || display.IsColorOutputEnabled())) {
			text = "\033[36m" + text + "\033[0m"
		}
		lines = append(lines, text)
		if line.NoWrap {
			wrappedLines = append(wrappedLines, text)
		} else {
			wrappedLines = append(wrappedLines, wrapLines([]string{text}, options.Width)...)
		}
	}
	if plain {
		return appendAfter(strings.Join(wrappedLines, "\n")+"\n", b.After)
	}
	if options.Width < 40 {
		return appendAfter(renderMicro(b, lines, options.Width), b.After)
	}
	if options.Width < 60 {
		mediumLines := make([]string, 0, len(semanticLines))
		for _, line := range semanticLines {
			text := line.Plain
			if options.Color && options.TTY && os.Getenv("NO_COLOR") == "" {
				text = "\033[36m" + text + "\033[0m"
			}
			if line.NoWrap {
				mediumLines = append(mediumLines, text)
			} else {
				mediumLines = append(mediumLines, wrapLines([]string{text}, options.Width)...)
			}
		}
		return appendAfter(strings.Join(mediumLines, "\n")+"\n", b.After)
	}
	if options.Width < 80 {
		return appendAfter(strings.Join(wrapLines(lines, options.Width), "\n")+"\n", b.After)
	}
	boxed := renderBox(lines, groupEnds, options.Width)
	if boxed != "" {
		return appendAfter(boxed, b.After)
	}
	return appendAfter(strings.Join(wrappedLines, "\n")+"\n", b.After)
}

// Write renders the banner and writes it once to destination.
func Write(destination io.Writer, b Banner, options BannerRenderOptions) error {
	output := Render(b, options)
	var err error
	logging.WithConsoleOutputLock(func() {
		_, err = io.WriteString(destination, output)
	})
	return err
}

// PrintStartupBanner writes a banner to stdout using the current terminal state.
func PrintStartupBanner(b Banner) {
	size := terminal.GetSize()
	termDumb := os.Getenv("TERM") == "dumb"
	tty := terminal.IsTerminal()
	options := BannerRenderOptions{
		Width: size.Cols, TTY: tty, TermDumb: termDumb,
		Plain: !tty || os.Getenv("NO_COLOR") != "" || termDumb || !display.IsEmojiOutputEnabled(),
		Color: display.IsColorOutputEnabled(), Emoji: display.IsEmojiOutputEnabled(),
	}
	_ = Write(os.Stdout, b, options)
}

func renderMicro(b Banner, lines []string, width int) string {
	firstURL := ""
	if len(b.URLs) > 0 {
		firstURL = b.URLs[0]
	}
	first := strings.TrimSpace(b.Micro)
	if first == "" {
		first = strings.TrimSpace(strings.TrimSpace(b.AppName) + " " + firstURL)
	}
	var out strings.Builder
	if displayWidth(first) <= width {
		out.WriteString(first)
		out.WriteByte('\n')
	} else {
		if firstURL != "" {
			if split := strings.LastIndex(first, " "); split > 0 {
				out.WriteString(strings.Join(wrapLines([]string{first[:split], first[split+1:]}, width), "\n"))
				out.WriteByte('\n')
			} else {
				out.WriteString(strings.Join(wrapLines([]string{first}, width), "\n"))
				out.WriteByte('\n')
			}
		} else {
			out.WriteString(strings.Join(wrapLines([]string{first}, width), "\n"))
			out.WriteByte('\n')
		}
	}
	for index, line := range lines {
		if index == 0 || (strings.Contains(line, firstURL) && firstURL != "") {
			continue
		}
		if index < len(b.Lines) && b.Lines[index].NoWrap {
			out.WriteString(line)
			out.WriteByte('\n')
			continue
		}
		for _, wrapped := range wrapLines([]string{line}, width) {
			out.WriteString(wrapped)
			out.WriteByte('\n')
		}
	}
	return out.String()
}

func appendAfter(rendered string, after []string) string {
	if len(after) == 0 {
		return rendered
	}
	var out strings.Builder
	out.WriteString(rendered)
	for _, line := range after {
		out.WriteString(line)
		out.WriteByte('\n')
	}
	return out.String()
}

func wrapLines(lines []string, width int) []string {
	var result []string
	for _, line := range lines {
		if displayWidth(line) <= width {
			result = append(result, line)
			continue
		}
		remaining := line
		for displayWidth(remaining) > width {
			cut := 0
			used := 0
			for index := 0; index < len(remaining); {
				if remaining[index] == '\033' {
					end := strings.IndexByte(remaining[index:], 'm')
					if end >= 0 {
						index += end + 1
						cut = index
						continue
					}
				}
				r, size := utf8.DecodeRuneInString(remaining[index:])
				rw := runewidth.RuneWidth(r)
				if used+rw > width {
					break
				}
				used += rw
				index += size
				cut = index
			}
			if cut == 0 {
				break
			}
			result = append(result, remaining[:cut])
			remaining = remaining[cut:]
		}
		if remaining != "" {
			result = append(result, remaining)
		}
	}
	return result
}

func renderBox(lines []string, groupEnds map[int]bool, width int) string {
	max := 0
	for _, line := range lines {
		if n := displayWidth(line); n > max {
			max = n
		}
	}
	for end := range groupEnds {
		if end > 0 && end < len(lines) {
			if n := runewidth.StringWidth("├" + strings.Repeat("─", max+2) + "┤"); n > width {
				return ""
			}
		}
	}
	boxWidth := max + 4
	if boxWidth > width {
		return ""
	}
	var out strings.Builder
	top := "╭" + strings.Repeat("─", boxWidth-2) + "╮"
	bottom := "╰" + strings.Repeat("─", boxWidth-2) + "╯"
	if strings.Contains(strings.Join(lines, ""), "\033[") {
		top = "\033[36m" + top + "\033[0m"
		bottom = "\033[36m" + bottom + "\033[0m"
	}
	out.WriteString(top + "\n")
	for index, line := range lines {
		if index > 0 && groupEnds[index] {
			separator := "├" + strings.Repeat("─", boxWidth-2) + "┤"
			if strings.Contains(strings.Join(lines, ""), "\033[") {
				separator = "\033[36m" + separator + "\033[0m"
			}
			out.WriteString(separator + "\n")
		}
		padding := boxWidth - 4 - displayWidth(line)
		fmt.Fprintf(&out, "│ %s%s │\n", line, strings.Repeat(" ", padding))
	}
	out.WriteString(bottom + "\n")
	return out.String()
}

func stripANSI(value string) string {
	var out strings.Builder
	inEscape := false
	for _, r := range value {
		if r == '\033' {
			inEscape = true
			continue
		}
		if inEscape {
			if r == 'm' {
				inEscape = false
			}
			continue
		}
		out.WriteRune(r)
	}
	return out.String()
}

func displayWidth(value string) int {
	return runewidth.StringWidth(stripANSI(value))
}
