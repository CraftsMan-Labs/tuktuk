package builtin

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

var omtLSPAccess omtIntelAccess

var lspPlugin = Plugin{
	ID: "omt-lsp",
	Title: "Language server",
	Permission: "Run explicitly configured isolated language servers on approved project files for diagnostics and navigation",
	Description: "Read diagnostics, hover information, definitions, and references from a local language server.",
	Open: openOmtLSP,
	SetEnabled: omtLSPAccess.set,
}

const omtLSPHelp = `Language server

Create omt-lsp.json (0600 or 0400) in the TukTuk home. Example:
{"profiles":[{"id":"go","root":"/path/to/project","files":["go.mod","main.go"],"executable":"/path/to/gopls","args":["serve"],"language":"go","runtime":["/usr/local/go"]}]}

List every file the server may read; no project configuration is discovered outside that list. Runtime paths are optional, administrator-owned files or directories such as a compiler or dynamic libraries. Choose a profile and file, then run diagnostics or enter line:column (1-based UTF-16 columns) for hover, definitions, or references. Selecting a result previews only approved source. Each query starts a fresh server (maximum 12 seconds). ` + omtIntelSandboxHelp

func openOmtLSP(ctx context.Context, host Host, req Request) (Page, error) {
	grant, err := omtLSPAccess.get(host)
	if err != nil {
		return Page{}, err
	}
	cfg, err := omtIntelReadConfig(host.Root, "lsp")
	if err != nil {
		return Page{}, err
	}
	if grant.ctx.Err() != nil {
		return Page{}, ErrDisabled
	}
	if req.Op == "open" {
		page := Page{Text: omtLSPHelp}
		for _, p := range cfg.Profiles {
			page.Actions = append(page.Actions, Action{Label: "Files: " + p.ID, Op: "files", Key: cfg.key(p.ID)+"|0"})
		}
		return page, nil
	}
	profileKey, rest, ok := strings.Cut(req.Key, "|")
	profile, valid := cfg.profile(profileKey)
	if !ok || !valid {
		return Page{}, ErrInvalid
	}
	if req.Op == "files" {
		offset, err := strconv.Atoi(rest)
		if err != nil || offset < 0 || offset >= len(profile.Files) || offset%80 != 0 {
			return Page{}, ErrInvalid
		}
		page := Page{Text: "Approved files in " + profile.ID, Actions: []Action{{Label: "Profiles", Op: "open"}}}
		for _, file := range profile.Files[offset:min(offset+80,len(profile.Files))] {
			page.Actions = append(page.Actions, Action{Label: omtIntelText(file, 200, false), Op: "file", Key: profileKey+"|"+file})
		}
		if offset+80 < len(profile.Files) {
			page.Actions = append(page.Actions, Action{Label: "More files", Op: "files", Key: profileKey+"|"+strconv.Itoa(offset+80)})
		}
		return page, nil
	}
	file, location, hasLocation := strings.Cut(rest, "|")
	if !profile.hasFile(file) || (hasLocation != (req.Op == "source")) {
		return Page{}, ErrInvalid
	}
	key := profileKey + "|" + file
	page := Page{Text: "Language server: " + omtIntelText(file, 384, false), Actions: omtLSPFileActions(key, profileKey)}
	switch req.Op {
	case "file":
		return page, nil
	case "source":
		pos, ok := omtLSPPositionInput(location)
		if !ok {
			return Page{}, ErrInvalid
		}
		text, err := omtLSPSourcePreview(profile.Root, file, pos)
		if err != nil {
			return Page{}, err
		}
		page.Text += "\n" + text
		return page, nil
	case "diagnostics", "hover", "definition", "references":
		if err := ctx.Err(); err != nil {
			return Page{}, err
		}
		var pos omtLSPPosition
		if req.Op != "diagnostics" {
			pos, ok = omtLSPPositionInput(req.Input)
			if !ok {
				return Page{}, ErrInvalid
			}
		} else if req.Input != "" {
			return Page{}, ErrInvalid
		}
		grant.mu.Lock()
		if grant.busy {
			grant.mu.Unlock()
			return Page{}, errors.New("a language server query is already running")
		}
		grant.busy = true
		grant.mu.Unlock()
		defer func() { grant.mu.Lock(); grant.busy = false; grant.mu.Unlock() }()
		opCtx, cancel := context.WithTimeout(grant.ctx, 12*time.Second)
		defer cancel()
		stop := context.AfterFunc(ctx, cancel)
		defer stop()
		return omtLSPQuery(opCtx, page, profile, profileKey, file, req.Op, pos)
	default:
		return Page{}, ErrInvalid
	}
}

func omtLSPFileActions(key, profileKey string) []Action {
	const prompt = "Enter the 1-based line:column (UTF-16), e.g. 12:5."
	return []Action{
		{Label:"Approved files", Op:"files", Key:profileKey+"|0"},
		{Label:"Run diagnostics", Op:"diagnostics", Key:key},
		{Label:"Hover information", Op:"hover", Key:key, Prompt:prompt},
		{Label:"Go to definition", Op:"definition", Key:key, Prompt:prompt},
		{Label:"Find references", Op:"references", Key:key, Prompt:prompt},
	}
}

type omtLSPPosition struct {
	Line int `json:"line"`
	Character int `json:"character"`
}
type omtLSPRange struct {
	Start omtLSPPosition `json:"start"`
	End omtLSPPosition `json:"end"`
}

func omtLSPPositionInput(input string) (omtLSPPosition, bool) {
	a,b,ok := strings.Cut(strings.TrimSpace(input), ":")
	if !ok {
		return omtLSPPosition{}, false
	}
	line,e1 := strconv.Atoi(a)
	col,e2 := strconv.Atoi(b)
	if e1 != nil || e2 != nil || line < 1 || col < 1 || line > 1_000_000 || col > 1_000_000 {
		return omtLSPPosition{}, false
	}
	return omtLSPPosition{line-1, col-1}, true
}

func omtLSPPositionIn(text string, pos omtLSPPosition) bool {
	i := -1
	for line := range strings.SplitSeq(text, "\n") {
		i++
		if i != pos.Line {
			continue
		}
		column := 0
		for _, r := range strings.TrimSuffix(line, "\r") {
			if column >= pos.Character {
				break
			}
			column++
			if r > 0xFFFF {
				column++
			}
		}
		return column == pos.Character
	}
	return false
}

func omtLSPURI(file string) string { return (&url.URL{Scheme:"file", Path:omtIntelWorkspace+"/"+file}).String() }

func omtLSPApprovedURI(p omtIntelProfile, uri string) (string, bool) {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme != "file" || (u.Host != "" && u.Host != "localhost") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", false
	}
	name, ok := strings.CutPrefix(u.Path, omtIntelWorkspace+"/")
	return name, ok && p.hasFile(name)
}

func omtLSPReadText(file *os.File) (string,error) {
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, omtIntelTextLimit+1))
	if err != nil || len(data) > omtIntelTextLimit || !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
		return "", errors.New("expected an approved UTF-8 text file of at most 256 KiB")
	}
	return string(data),nil
}

func omtLSPSourcePreview(root, name string, pos omtLSPPosition) (string,error) {
	dir,err := omtIntelProject(root)
	if err != nil { return "", errors.New("project unavailable") }
	defer dir.Close()
	file,_,err := omtIntelSource(dir,name)
	if err != nil { return "", errors.New("approved source unavailable") }
	text,err := omtLSPReadText(file)
	if err != nil { return "", err }
	if !omtLSPPositionIn(text,pos) { return "", errors.New("the current source no longer contains this location") }
	var b strings.Builder
	fmt.Fprintf(&b,"Current source around %d:%d\n",pos.Line+1,pos.Character+1)
	i := -1
	for line := range strings.SplitSeq(text, "\n") {
		i++
		if i > pos.Line+5 { break }
		if i < pos.Line-5 { continue }
		marker := " "
		if i == pos.Line { marker = ">" }
		fmt.Fprintf(&b,"%s %d  %s\n",marker,i+1,omtIntelText(line,320,false))
	}
	return b.String(),nil
}

type omtLSPMessage struct {
	Version string `json:"jsonrpc"`
	ID json.RawMessage `json:"id"`
	Method string `json:"method"`
	Params json.RawMessage `json:"params"`
	Result json.RawMessage `json:"result"`
	Error *struct{ Message string `json:"message"` } `json:"error"`
}

type omtLSPClient struct {
	wire *omtIntelWire
	id int
	uri string
	diagnostics json.RawMessage
}

func (c *omtLSPClient) notify(ctx context.Context, method string, params any) error {
	return c.wire.send(ctx, map[string]any{"jsonrpc":"2.0","method":method,"params":params})
}

func (c *omtLSPClient) message(ctx context.Context) (omtLSPMessage,error) {
	var msg omtLSPMessage
	select {
	case data,ok := <-c.wire.frames:
		if !ok || json.Unmarshal(data,&msg) != nil || msg.Version != "2.0" {
			return msg,errOmtIntelProtocol
		}
	case <-ctx.Done():
		return msg,ctx.Err()
	}
	if msg.Method == "textDocument/publishDiagnostics" && len(msg.ID) == 0 {
		var params struct { URI string `json:"uri"`; Diagnostics json.RawMessage `json:"diagnostics"` }
		if json.Unmarshal(msg.Params,&params) == nil && params.URI == c.uri && len(params.Diagnostics) != 0 {
			c.diagnostics = params.Diagnostics
		}
	}
	if msg.Method != "" && len(msg.ID) != 0 {
		// Maintain the protocol without granting edits, tool use or other side effects.
		response := map[string]any{"jsonrpc":"2.0","id":msg.ID}
		switch msg.Method {
		case "workspace/configuration":
			var params struct { Items []json.RawMessage `json:"items"` }
			if json.Unmarshal(msg.Params,&params) != nil || len(params.Items) > 32 { return msg,errOmtIntelProtocol }
			response["result"] = make([]any,len(params.Items))
		case "workspace/workspaceFolders":
			response["result"] = omtLSPFolders()
		case "window/workDoneProgress/create":
			response["result"] = nil
		default:
			response["error"] = map[string]any{"code":-32601,"message":"Client operation not supported"}
		}
		if err := c.wire.send(ctx,response); err != nil { return msg,err }
	}
	return msg,nil
}

func (c *omtLSPClient) call(ctx context.Context, method string, params any) (json.RawMessage,error) {
	c.id++
	if err := c.wire.send(ctx,map[string]any{"jsonrpc":"2.0","id":c.id,"method":method,"params":params}); err != nil { return nil,err }
	for {
		msg,err := c.message(ctx)
		if err != nil { return nil,err }
		if msg.Method != "" || string(msg.ID) != strconv.Itoa(c.id) { continue }
		if msg.Error != nil { return nil,fmt.Errorf("language server rejected %s: %s",method,omtIntelText(msg.Error.Message,240,false)) }
		if len(msg.Result) == 0 { return nil,errOmtIntelProtocol }
		return msg.Result,nil
	}
}

func omtLSPFolders() []map[string]string {
	return []map[string]string{{"uri":"file:///workspace","name":"workspace"}}
}

func omtLSPQuery(ctx context.Context, page Page, profile omtIntelProfile, key,file,op string,pos omtLSPPosition) (Page,error) {
	snapshot,err := omtIntelSnapshot(ctx,profile)
	if err != nil { return Page{},err }
	selected,err := os.Open(snapshot+"/"+file)
	if err != nil { os.RemoveAll(snapshot); return Page{}, errors.New("approved source unavailable") }
	text,err := omtLSPReadText(selected)
	if err == nil && op != "diagnostics" && !omtLSPPositionIn(text,pos) {
		err = errors.New("line:column is outside the selected source or splits a Unicode character")
	}
	if err != nil { os.RemoveAll(snapshot); return Page{},err }
	wire,err := omtIntelStart(ctx,profile,snapshot,12*time.Second,16<<20)
	if err != nil { return Page{},err }
	defer wire.stop()
	return omtLSPInteract(ctx, wire, page, profile, key, file, op, text, pos)
}

func omtLSPInteract(ctx context.Context, wire *omtIntelWire, page Page, profile omtIntelProfile, key, file, op, text string, pos omtLSPPosition) (Page, error) {
	client := omtLSPClient{wire:wire,uri:omtLSPURI(file)}
	init,err := client.call(ctx,"initialize",map[string]any{
		"processId":nil,"rootUri":"file:///workspace","workspaceFolders":omtLSPFolders(),
		"capabilities":map[string]any{
			"general":map[string]any{"positionEncodings":[]string{"utf-16"}},
			"workspace":map[string]any{"configuration":true,"workspaceFolders":true},
			"textDocument":map[string]any{"diagnostic":map[string]any{},"definition":map[string]any{"linkSupport":true}},
		},
	})
	if err != nil { return Page{},fmt.Errorf("could not initialize the isolated language server: %w",err) }
	var capabilities struct { Capabilities struct {
		Encoding string `json:"positionEncoding"`
		Diagnostic json.RawMessage `json:"diagnosticProvider"`
	} `json:"capabilities"` }
	if json.Unmarshal(init,&capabilities) != nil || (capabilities.Capabilities.Encoding != "" && capabilities.Capabilities.Encoding != "utf-16") {
		return Page{},errors.New("language server must support UTF-16 positions")
	}
	if err := client.notify(ctx,"initialized",map[string]any{}); err != nil { return Page{},err }
	if err := client.notify(ctx,"textDocument/didOpen",map[string]any{"textDocument":map[string]any{
		"uri":client.uri,"version":1,"languageId":profile.Language,"text":text,
	}}); err != nil { return Page{},err }
	params := map[string]any{"textDocument":map[string]string{"uri":client.uri}}
	if op == "diagnostics" {
		diagnostic := capabilities.Capabilities.Diagnostic
		if len(diagnostic) != 0 && string(diagnostic) != "null" && string(diagnostic) != "false" {
			result,err := client.call(ctx,"textDocument/diagnostic",params)
			if err != nil { return Page{},err }
			var report struct { Items json.RawMessage `json:"items"` }
			if json.Unmarshal(result,&report) != nil || len(report.Items) == 0 { return Page{},errOmtIntelProtocol }
			client.diagnostics = report.Items
		}
		for len(client.diagnostics) == 0 {
			if _,err := client.message(ctx); err != nil { return Page{},fmt.Errorf("no diagnostics were published: %w",err) }
		}
		return omtLSPDiagnostics(page,key,file,client.diagnostics)
	}
	params["position"] = pos
	if op == "references" { params["context"] = map[string]bool{"includeDeclaration":true} }
	result,err := client.call(ctx,"textDocument/"+op,params)
	if err != nil { return Page{},err }
	if op != "hover" { return omtLSPLocations(page,profile,key,result) }
	var hover struct { Contents json.RawMessage `json:"contents"` }
	if json.Unmarshal(result,&hover) != nil { return Page{},errOmtIntelProtocol }
	parts := omtLSPHover(hover.Contents)
	if parts == "" { parts = "No hover information." }
	page.Text += "\n\n" + parts
	return page,nil
}

func omtLSPHover(data json.RawMessage) string {
	var parts []json.RawMessage
	if len(data) == 0 { return "" }
	if data[0] == '[' {
		if json.Unmarshal(data,&parts) != nil { return "" }
	} else { parts = []json.RawMessage{data} }
	var b strings.Builder
	for _,part := range parts[:min(len(parts),8)] {
		var text string
		if json.Unmarshal(part,&text) != nil {
			var obj struct { Value string `json:"value"` }
			if json.Unmarshal(part,&obj) != nil { continue }
			text = obj.Value
		}
		if text != "" {
			if b.Len() != 0 { b.WriteString("\n") }
			b.WriteString(omtIntelText(text,500,true))
		}
	}
	return b.String()
}

func omtLSPDiagnostics(page Page,key,file string,data json.RawMessage) (Page,error) {
	var items []struct {
		Range omtLSPRange `json:"range"`
		Severity int `json:"severity"`
		Message string `json:"message"`
	}
	if json.Unmarshal(data,&items) != nil { return Page{},errOmtIntelProtocol }
	var b strings.Builder
	fmt.Fprintf(&b,"\n\n%d diagnostic(s)",len(items))
	severities := [...]string{"diagnostic","error","warning","information","hint"}
	for _,item := range items[:min(len(items),32)] {
		name := severities[0]
		if item.Severity > 0 && item.Severity < len(severities) { name = severities[item.Severity] }
		loc,ok := omtLSPLocation(item.Range.Start)
		if !ok { continue }
		fmt.Fprintf(&b,"\n%s %s: %s",loc,name,omtIntelText(item.Message,300,false))
		page.Actions = append(page.Actions,Action{Label:"Source at "+loc,Op:"source",Key:key+"|"+file+"|"+loc})
	}
	if len(items) > 32 { b.WriteString("\nAdditional diagnostics omitted.") }
	page.Text += b.String()
	return page,nil
}

func omtLSPLocation(pos omtLSPPosition) (string, bool) {
	if pos.Line < 0 || pos.Character < 0 || pos.Line >= 1_000_000 || pos.Character >= 1_000_000 {
		return "", false
	}
	return fmt.Sprintf("%d:%d", pos.Line+1, pos.Character+1), true
}

func omtLSPLocations(page Page, profile omtIntelProfile,key string,data json.RawMessage) (Page,error) {
	type location struct {
		URI string `json:"uri"`
		Range omtLSPRange `json:"range"`
		Target string `json:"targetUri"`
		Selection omtLSPRange `json:"targetSelectionRange"`
	}
	var items []location
	if len(data) == 0 { return Page{},errOmtIntelProtocol }
	if data[0] == '{' {
		items = make([]location,1)
		if json.Unmarshal(data,&items[0]) != nil { return Page{},errOmtIntelProtocol }
	} else if json.Unmarshal(data,&items) != nil { return Page{},errOmtIntelProtocol }
	shown := 0
	var b strings.Builder
	for _,item := range items {
		uri,pos := item.URI,item.Range.Start
		if item.Target != "" { uri,pos = item.Target,item.Selection.Start }
		file,approved := omtLSPApprovedURI(profile,uri)
		loc,valid := omtLSPLocation(pos)
		if !approved || !valid { continue }
		label := omtIntelText(file,200,false)+":"+loc
		fmt.Fprintf(&b,"\n%s",label)
		page.Actions = append(page.Actions,Action{Label:label,Op:"source",Key:key+"|"+file+"|"+loc})
		shown++
		if shown == 32 { break }
	}
	page.Text += fmt.Sprintf("\n\n%d approved location(s) shown; %d omitted.",shown,len(items)-shown)+b.String()
	return page,nil
}
