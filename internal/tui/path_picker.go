package tui

import (
	"slices"
	"strings"

	"tuktuk/internal/plan"
	"tuktuk/internal/workspace"
)

type pathPicker struct {
	grant   *workspace.Grant
	word    string
	matches []string
	index   int
	hidden  bool
}

// The model catalog already carries every approved path. Completion never
// opens a file and never sends a search request or a draft to the server.
func (c *conversation) pathChoices(tab bool) *pathPicker {
	p := &c.paths
	g := c.target.grant
	if g == nil || c.target.mode != "local" || c.cursor == 0 || strings.HasPrefix(c.draft, "/") {
		p.word = ""
		return nil
	}
	before := c.draft[:c.cursor]
	word := before[strings.LastIndexAny(before, " \t\r\n")+1:]
	query, mention := strings.CutPrefix(word, "@")
	if word == "" || len(query) > 256 || !mention && !tab && word != p.word {
		p.word = ""
		return nil
	}
	if word != p.word || g != p.grant {
		p.word, p.grant, p.index, p.hidden = word, g, 0, false
		p.matches = p.matches[:0]
		prefix := query[:strings.LastIndexByte(query, '/')+1]
		for _, file := range g.Files {
			if !strings.HasPrefix(file, prefix) || !strings.Contains(file, query) {
				continue
			}
			if strings.HasPrefix(file, query) {
				if i := strings.IndexByte(file[len(query):], '/'); i >= 0 {
					file = file[:len(query)+i+1]
				}
			}
			p.matches = append(p.matches, file)
		}
		slices.Sort(p.matches)
		p.matches = slices.Compact(p.matches)
	}
	if tab {
		p.hidden = false
	}
	if p.hidden || len(p.matches) == 0 {
		return nil
	}
	return p
}

func (a *console) completePathKey(k key) bool {
	switch k.name {
	case "up", "down", "esc", "enter", "\t":
	default:
		return false
	}
	c := &a.chat
	p := c.pathChoices(k.name == "\t")
	if p == nil {
		return false
	}
	switch k.name {
	case "up", "down":
		p.index = cycle(p.index, len(p.matches), k.name)
	case "esc":
		p.hidden = true
	default:
		path := p.matches[p.index]
		if strings.HasSuffix(path, "/") {
			path = "@" + path
		} else if c.cursor == len(c.draft) {
			path += " "
		}
		if len(c.draft)-len(p.word)+len(path) > plan.MaxModelPromptBytes {
			a.notice = "Path would exceed 16 KiB"
			return true
		}
		c.replaceDraft(c.cursor-len(p.word), c.cursor, path)
		c.draftSource = c.target.modelKey()
		p.word, a.notice = "", ""
	}
	return true
}

func (a *console) drawPathChoices(set func(int, string, string), statusRow, room, width int) bool {
	p := a.chat.pathChoices(false)
	if p == nil {
		return false
	}
	count := min(4, room, len(p.matches))
	first := max(0, p.index-count+1)
	for i, path := range p.matches[first : first+count] {
		prefix, style := "  ", ""
		if first+i == p.index {
			prefix, style = "> ", "1;7;36"
		}
		if len(path) > width-2 {
			path = "..." + path[len(path)-(width-5):]
		}
		set(statusRow-count+i, prefix+path, style)
	}
	return true
}
