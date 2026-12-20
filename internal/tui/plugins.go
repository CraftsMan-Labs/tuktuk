package tui

import (
	"fmt"
	"strings"

	"tuktuk/internal/extensions"
)

type pluginPanel struct {
	mode    string
	live    []extensions.Widget
	cards   []extensions.CardInfo
	index   int
	current extensions.Preview
	request pluginRequest
	tools   builtinPanel
}

func appendWidgets(lines []string, widgets []extensions.Widget) []string {
	for _, w := range widgets {
		lines = append(lines, "", "["+w.ID+"] "+quote(w.Title))
		for line := range strings.SplitSeq(w.Text, "\n") {
			lines = append(lines, "  "+printable(line))
		}
	}
	return lines
}

func (a *console) openPlugins() {
	a.overlay("plugins")
	a.plugins = pluginPanel{mode: "list", live: a.plugins.live}
	a.pluginLoad(pluginRequest{verb: "list"})
}

func (a *console) pluginLoad(req pluginRequest) {
	a.notice = ""
	a.load(query{kind: "plugins", plugin: &req})
}

func (a *console) pluginPage(mode string, lines ...string) {
	a.plugins.mode = mode
	a.scroll, a.input, a.notice = 0, "", ""
	a.lines = lines
	a.rebuild()
}

func (a *console) showLiveCards() {
	a.lines = appendWidgets([]string{"Live inspector  /  display only"}, a.plugins.live)
	if len(a.plugins.live) == 0 {
		a.lines = append(a.lines, "No active cards.")
	}
	a.rebuild()
}

func previewLines(c extensions.Preview) []string {
	lines := []string{fmt.Sprintf("%s   /   v%d   /   %s", c.ID, c.Version, c.State),
		"Permissions: " + strings.Join(c.Permissions, ", "), "", "Title: " + quote(c.Title), "Body: " + quote(c.Text)}
	if c.Version == 2 {
		lines = append(lines, "", "Raw body only. Review both files and grant or revoke transforms offline.")
	}
	return lines
}

func (a *console) pluginResult(req *pluginRequest, u update) {
	p := &a.plugins
	if u.err != nil {
		a.notice = u.err.Error()
		if p.mode == "confirm" {
			a.pluginPage("error", "Action not confirmed: "+req.verb, u.err.Error(), "Check the inventory before retrying.")
			p.request = pluginRequest{}
		}
		return
	}
	switch req.verb {
	case "list":
		p.cards = u.cards
		p.index = min(p.index, max(0, len(p.cards)-1))
		p.current, p.request = extensions.Preview{}, pluginRequest{}
	case "preview":
		p.current = u.preview
		a.pluginPage("preview", previewLines(u.preview)...)
	case "archive":
		candidate := u.preview
		if p.mode == "update" && (candidate.ID != p.current.ID || candidate.Version != p.current.Version) {
			a.notice = "Choose the same card ID and version"
			return
		}
		p.request = pluginRequest{verb: p.mode, id: candidate.ID, data: req.data}
		lines := previewLines(candidate)
		if p.mode == "update" {
			p.request.revision = p.current.Revision
			lines = append(lines, "", "Replace the reviewed package. It will remain inactive.")
		} else {
			lines = append(lines, "", "Import without enabling. No permissions will be granted.")
		}
		a.pluginPage("confirm", lines...)
	default:
		a.openPlugins()
		a.notice = req.verb + " complete: " + req.id
	}
}

func (a *console) pluginKey(k key) {
	p := &a.plugins
	if p.tools.active {
		a.builtinKey(k)
		return
	}
	if a.busy() {
		if k.name == "esc" && (a.pending.plugin.verb == "list" || a.pending.plugin.verb == "preview" || a.pending.plugin.verb == "archive") {
			a.stopRequest()
			if p.mode == "list" {
				a.closeLayer()
			}
		}
		return
	}
	if k.name == "esc" {
		if p.mode == "list" {
			*p = pluginPanel{live: p.live}
			a.closeLayer()
		} else {
			a.openPlugins()
		}
		return
	}
	switch p.mode {
	case "list":
		a.notice = ""
		switch k.name {
		case "up", "k", "wheel-up":
			p.index = max(0, p.index-1)
		case "down", "j", "wheel-down":
			p.index = max(0, min(len(p.cards)-1, p.index+1))
		case "b":
			a.openBuiltins()
		case "r":
			a.openPlugins()
		case "l":
			p.mode = "live"
			a.notice = ""
			a.showLiveCards()
		case "i":
			a.pluginPage("import", "Preview a local .tuk archive before importing.", "Enter a path on this computer. No shell expansion.")
		case "enter":
			if len(p.cards) > 0 {
				a.pluginLoad(pluginRequest{verb: "preview", id: p.cards[p.index].ID})
			}
		}
	case "confirm":
		if a.typedApproval(k, p.request.verb) {
			a.pluginLoad(p.request)
		}
	case "import", "update", "export":
		if k.name != "enter" {
			a.edit(k)
			return
		}
		file := a.input
		if !strings.HasSuffix(file, ".tuk") || strings.ContainsAny(file, "\r\n\x00") {
			a.notice = "Enter a .tuk file path"
			return
		}
		if p.mode == "export" {
			p.request = pluginRequest{verb: "export", id: p.current.ID, file: file}
			a.pluginPage("confirm", "Export enabled card: "+p.current.ID, "Save to "+quote(file), "Existing files will not be overwritten.")
			return
		}
		data, err := readArchive(file)
		if err != nil {
			a.notice = err.Error()
			return
		}
		a.pluginLoad(pluginRequest{verb: "archive", data: data})
	case "preview":
		c := p.current
		var verb, message string
		switch {
		case k.name == "e" && c.Version == 1 && c.State != "enabled":
			verb, message = "enable", "Grant display access in both clients. Valid text edits reload live."
		case k.name == "d" && c.Version == 1 && c.State == "enabled":
			verb, message = "disable", "Stop displaying this card and retain its files."
		case k.name == "x" && c.State == "enabled":
			a.pluginPage("export", "Export "+c.ID+" to a new .tuk archive. Grants are not included.")
			return
		case k.name == "u" && c.State != "enabled":
			a.pluginPage("update", "Choose the replacement .tuk for "+c.ID+". The package will stay inactive.")
			return
		case k.name == "r" && c.State != "enabled":
			verb, message = "remove", "Permanently remove this package and its two files."
		default:
			a.move(k.name)
			return
		}
		p.request = pluginRequest{verb: verb, id: c.ID, revision: c.Revision}
		a.pluginPage("confirm", append(previewLines(c), "", message)...)
	default:
		a.move(k.name)
	}
}
