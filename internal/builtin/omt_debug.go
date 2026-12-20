package builtin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"tuktuk/internal/home"
)

var omtDebugAccess omtIntelAccess

var debugPlugin = Plugin{
	ID: "omt-debug",
	Title: "Debugger",
	Permission: "Launch explicitly approved debug targets with a configured, isolated Debug Adapter Protocol adapter and control their execution",
	Description: "Use breakpoints, stepping, stack frames, and read-only variables in a sandboxed DAP session.",
	Open: openOmtDebug,
	SetEnabled: omtDebugAccess.set,
}

const omtDebugHelp = `Debugger

Create omt-debug.json (0600 or 0400) in the TukTuk home. Example:
{"profiles":[{"id":"native","root":"/path/to/project","files":["build/demo","src/main.c"],"executable":"/usr/bin/lldb-dap","program":"build/demo","runtime":["/usr/lib/llvm-19","/lib/x86_64-linux-gnu","/lib64/ld-linux-x86-64.so.2"]}]}

Use an adapter that speaks DAP over stdio and accepts a launch with program, cwd, args and stopOnEntry. Adjust runtime paths for your installation. Set fixed adapter args in args and target arguments in programArgs. List the prebuilt target and every project file needed for execution or source inspection. Compile targets with sandbox source paths if needed (e.g. C/C++ -fdebug-prefix-map=/path/to/project=/workspace). No terminal or user-supplied launch options, attach, evaluation, or variable writes are allowed.

Review and confirm a launch within one minute; the reviewed snapshot is the one launched. Set breakpoints, resume or step, inspect threads, frames and variables, and explicitly stop. Refresh retrieves the current session state. A session ends after five minutes or when the plugin is disabled. ` + omtIntelSandboxHelp

type omtDebugApproval struct {
	key, snapshot string
	ctx context.Context
	cancel context.CancelFunc
}

func openOmtDebug(ctx context.Context, host Host, req Request) (Page, error) {
	grant, err := omtDebugAccess.get(host)
	if err != nil { return Page{},err }
	grant.mu.Lock()
	session := grant.debug
	grant.mu.Unlock()
	cfg, err := omtIntelReadConfig(host.Root,"debug")
	if session != nil && (err != nil || session.config != cfg.revision) {
		session.end("Owner configuration changed; the debugger was stopped.")
	}
	if err != nil { return Page{},err }
	if grant.ctx.Err() != nil {
		return Page{}, ErrDisabled
	}
	if req.Op == "help" {
		return Page{Text: omtDebugHelp, Actions: []Action{{Label: "Debugger", Op: "open"}}}, nil
	}
	if req.Op == "open" {
		if session != nil && session.active() { return session.page(),nil }
		page := Page{Text:omtDebugHelp}
		if session != nil { page.Text = session.page().Text + "\n\n" + page.Text }
		for _,profile := range cfg.Profiles {
			page.Actions = append(page.Actions,Action{Label:"Review launch: "+profile.ID,Op:"review-launch",Key:cfg.key(profile.ID)})
		}
		return page,nil
	}
	if req.Op == "review-launch" || req.Op == "launch" {
		key,_,hasToken := strings.Cut(req.Key,"|")
		profile,ok := cfg.profile(key)
		if !ok || hasToken != (req.Op == "launch") || req.Input != "" { return Page{},ErrInvalid }
		return omtDebugLaunch(ctx,grant,cfg,profile,req)
	}
	if session == nil || session.config != cfg.revision { return Page{},ErrInvalid }
	return session.action(ctx,req)
}

func omtDebugLaunch(ctx context.Context,grant *omtIntelGrant,cfg omtIntelConfig,profile omtIntelProfile,req Request) (Page,error) {
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	grant.mu.Lock()
	if grant.ctx.Err() != nil {
		grant.mu.Unlock()
		return Page{},ErrDisabled
	}
	if req.Op == "launch" && grant.debug != nil && grant.debug.launchKey == req.Key {
		session := grant.debug
		grant.mu.Unlock()
		return session.page(), nil
	}
	if grant.busy || (grant.debug != nil && grant.debug.active()) {
		grant.mu.Unlock()
		return Page{},errors.New("a debugger is already starting or active")
	}
	approval := grant.approval
	if req.Op == "launch" && (approval == nil || approval.key != req.Key || approval.ctx.Err() != nil) {
		grant.mu.Unlock()
		return Page{},errors.New("launch approval expired or was already used; review again")
	}
	grant.busy = true
	if approval != nil {
		grant.approval = nil
		approval.cancel()
		if req.Op == "review-launch" { os.RemoveAll(approval.snapshot) }
	}
	grant.mu.Unlock()
	defer func(){ grant.mu.Lock(); grant.busy = false; grant.mu.Unlock() }()

	opCtx,cancel := context.WithTimeout(grant.ctx,12*time.Second)
	defer cancel()
	stop := context.AfterFunc(ctx,cancel)
	defer stop()
	if req.Op == "review-launch" {
		snapshot,err := omtIntelSnapshot(opCtx,profile)
		if err != nil { return Page{},err }
		if err := opCtx.Err(); err != nil { os.RemoveAll(snapshot); return Page{},err }
		approvalCtx,expire := context.WithTimeout(grant.ctx,time.Minute)
		approval = &omtDebugApproval{key:req.Key+"|"+home.Token(16),snapshot:snapshot,ctx:approvalCtx,cancel:expire}
		grant.mu.Lock()
		grant.approval = approval
		grant.mu.Unlock()
		context.AfterFunc(approvalCtx,func(){
			grant.mu.Lock()
			if grant.approval != approval { grant.mu.Unlock(); return }
			grant.approval = nil
			grant.mu.Unlock()
			os.RemoveAll(approval.snapshot)
		})
		args := omtIntelText(fmt.Sprintf("%q",profile.ProgramArgs),600,false)
		return Page{Text:fmt.Sprintf("Review debugger launch\n\nProfile: %s\nAdapter: %s\nTarget: %s\nTarget arguments: %s\nApproved snapshot files: %d\nExternal network and host writes are blocked.",profile.ID,omtIntelText(profile.Executable,300,false),omtIntelText(profile.Program,384,false),args,len(profile.Files)),Actions:[]Action{
			{Label:"Launch debugger",Op:"launch",Key:approval.key,Confirm:"Run the approved target and adapter in the sandbox?"},
			{Label:"Back",Op:"open"},
		}},nil
	}
	if err := opCtx.Err(); err != nil { os.RemoveAll(approval.snapshot); return Page{},err }
	wire,err := omtIntelStart(grant.ctx,profile,approval.snapshot,5*time.Minute,64<<20)
	if err != nil { return Page{},err }
	s := &omtDebugSession{
		wire:wire,profile:profile,id:home.Token(16),config:cfg.revision,snapshot:approval.snapshot,
		launchKey: req.Key,
		gate:make(chan struct{},1),initialized:make(chan struct{}),pending:make(map[int]chan omtDebugPacket),
		revision:1,thread:-1,status:"Starting debugger…",
	}
	go s.receive()
	if err := s.launch(opCtx); err != nil {
		s.end("Debugger startup failed.")
		return Page{},fmt.Errorf("could not launch the isolated debugger: %w",err)
	}
	grant.mu.Lock()
	grant.debug = s
	grant.mu.Unlock()
	return s.page(),nil
}

type omtDebugPacket struct {
	Seq int `json:"seq"`
	Type string `json:"type"`
	Command string `json:"command"`
	Event string `json:"event"`
	RequestSeq int `json:"request_seq"`
	Success bool `json:"success"`
	Message string `json:"message"`
	Body json.RawMessage `json:"body"`
}

type omtDebugSession struct {
	wire *omtIntelWire
	profile omtIntelProfile
	id,config,snapshot string
	launchKey string
	gate chan struct{}
	initialized chan struct{}
	initOnce sync.Once
	outMu sync.Mutex
	seq int
	mu sync.Mutex
	pending map[int]chan omtDebugPacket
	done,paused bool
	thread,revision int
	status string
	output []string
	last omtDebugCommandResult
}

type omtDebugCommandResult struct {
	request Request
	page Page
	err error
}

func (s *omtDebugSession) send(ctx context.Context, msg map[string]any, reply chan omtDebugPacket) (int,error) {
	s.outMu.Lock()
	defer s.outMu.Unlock()
	if s.seq >= 2048 { return 0,errOmtIntelProtocol }
	s.seq++
	seq := s.seq
	msg["seq"] = seq
	if reply != nil {
		s.mu.Lock()
		s.pending[seq] = reply
		s.mu.Unlock()
	}
	if err := s.wire.send(ctx,msg); err != nil {
		s.remove(seq)
		return 0,err
	}
	return seq,nil
}

func (s *omtDebugSession) remove(seq int) {
	s.mu.Lock()
	delete(s.pending,seq)
	s.mu.Unlock()
}

func (s *omtDebugSession) begin(ctx context.Context,command string,args any) (int,chan omtDebugPacket,error) {
	reply := make(chan omtDebugPacket,1)
	seq,err := s.send(ctx,map[string]any{"type":"request","command":command,"arguments":args},reply)
	return seq,reply,err
}

var errOmtDebugStopped = errors.New("the debugger stopped before replying")

type omtDebugRejected string
func (e omtDebugRejected) Error() string { return string(e) }

func omtDebugResult(packet omtDebugPacket, command string) (json.RawMessage,error) {
	if packet.Command != command { return nil,errOmtIntelProtocol }
	if !packet.Success {
		message := omtIntelText(packet.Message,280,false)
		if message == "" { message = "request rejected" }
		return nil,omtDebugRejected("adapter rejected " + command + ": " + message)
	}
	return packet.Body,nil
}

func (s *omtDebugSession) await(ctx context.Context,reply chan omtDebugPacket,command string) (json.RawMessage,error) {
	select {
	case packet := <-reply:
		return omtDebugResult(packet,command)
	case <-s.wire.ctx.Done():
		select {
		case packet := <-reply:
			return omtDebugResult(packet, command)
		default:
			return nil, errOmtDebugStopped
		}
	case <-ctx.Done():
		return nil,ctx.Err()
	}
}

func (s *omtDebugSession) call(ctx context.Context,command string,args any) (json.RawMessage,error) {
	seq,reply,err := s.begin(ctx,command,args)
	if err != nil { return nil,err }
	defer s.remove(seq)
	return s.await(ctx,reply,command)
}

func (s *omtDebugSession) receive() {
	defer s.end("Debugger exited or reached an isolation limit.")
	for {
		var frame []byte
		select {
		case msg, ok := <-s.wire.frames:
			if !ok {
				return
			}
			frame = msg
		case <-s.wire.ctx.Done():
			return
		}
		var packet omtDebugPacket
		if json.Unmarshal(frame,&packet) != nil {
			s.end("Invalid debugger protocol response; debugger stopped.")
			return
		}
		switch packet.Type {
		case "response":
			s.mu.Lock()
			channel := s.pending[packet.RequestSeq]
			if channel != nil {
				delete(s.pending,packet.RequestSeq)
				channel <- packet
			}
			s.mu.Unlock()
		case "event":
			s.event(packet)
		case "request":
			// In particular, never honor the runInTerminal or startDebugging reverse requests.
			_,err := s.send(s.wire.ctx,map[string]any{"type":"response","request_seq":packet.Seq,"command":omtIntelText(packet.Command,128,false),"success":false,"message":"Client operation not supported"},nil)
			if err != nil { s.end("Could not reject an adapter request; debugger stopped."); return }
		default:
			s.end("Invalid debugger protocol response; debugger stopped.")
			return
		}
	}
}

func (s *omtDebugSession) event(packet omtDebugPacket) {
	switch packet.Event {
	case "initialized":
		s.initOnce.Do(func(){ close(s.initialized) })
	case "terminated":
		s.end("Debug session terminated.")
	case "stopped", "continued":
		var event struct { Thread *int `json:"threadId"`; Reason string `json:"reason"` }
		if json.Unmarshal(packet.Body,&event) != nil { return }
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.done { return }
		s.revision++
		s.paused = packet.Event == "stopped"
		if event.Thread != nil && *event.Thread >= 0 { s.thread = *event.Thread }
		s.status = "Running."
		if s.paused { s.status = "Paused: " + omtIntelText(event.Reason,150,false) }
	case "output":
		var event struct { Text string `json:"output"`; Category string `json:"category"` }
		if json.Unmarshal(packet.Body,&event) != nil { return }
		if event.Category != "" && event.Category != "console" && event.Category != "stdout" && event.Category != "stderr" && event.Category != "important" { return }
		text := omtIntelText(event.Text,500,true)
		if text == "" { return }
		s.mu.Lock()
		if len(s.output) == 8 { s.output = slices.Delete(s.output,0,1) }
		s.output = append(s.output,text)
		s.mu.Unlock()
	}
}

func (s *omtDebugSession) end(status string) {
	s.mu.Lock()
	if !s.done {
		s.done,s.paused,s.status = true,false,status
		s.revision++
	}
	s.mu.Unlock()
	s.wire.stop()
}

func (s *omtDebugSession) active() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.done {
		return true
	}
	select {
	case <-s.wire.exited:
		return false
	default:
		return true
	}
}

func (s *omtDebugSession) launch(ctx context.Context) error {
	result,err := s.call(ctx,"initialize",map[string]any{
		"adapterID":s.profile.ID,"clientID":"tuktuk","pathFormat":"path","linesStartAt1":true,"columnsStartAt1":true,
		"supportsVariableType":true,"supportsVariablePaging":true,"supportsRunInTerminalRequest":false,
	})
	if err != nil { return err }
	var capabilities struct { ConfigDone bool `json:"supportsConfigurationDoneRequest"` }
	if len(result) != 0 && json.Unmarshal(result,&capabilities) != nil { return errOmtIntelProtocol }
	args := s.profile.ProgramArgs
	if args == nil { args = []string{} }
	seq,launch,err := s.begin(ctx,"launch",map[string]any{
		"program":omtIntelWorkspace+"/"+s.profile.Program,"cwd":omtIntelWorkspace,"args":args,"stopOnEntry":true,"noDebug":false,
	})
	if err != nil { return err }
	defer s.remove(seq)
	for waiting := true; waiting; {
		select {
		case packet := <-launch:
			if _,err := omtDebugResult(packet,"launch"); err != nil { return err }
			launch = nil
		case <-s.initialized:
			waiting = false
		case <-s.wire.ctx.Done():
			return errOmtDebugStopped
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	if capabilities.ConfigDone {
		if _,err := s.call(ctx,"configurationDone",map[string]any{}); err != nil { return err }
	}
	if launch != nil {
		if _,err := s.await(ctx,launch,"launch"); err != nil { return err }
	}
	s.mu.Lock()
	if !s.done && s.status == "Starting debugger…" { s.status = "Running; refresh for the next stop." }
	s.mu.Unlock()
	return nil
}

func (s *omtDebugSession) key(revision int, arg string) string {
	return s.id+"|"+strconv.Itoa(revision)+"|"+arg
}

func (s *omtDebugSession) page() Page {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.pageLocked()
}

func (s *omtDebugSession) pageLocked() Page {
	page := Page{Text:"Debugger: "+s.profile.ID+"\n\n"+s.status,Actions:[]Action{{Label:"Refresh",Op:"open"}}}
	if s.done {
		page.Actions[0].Label = "Debugger profiles"
	} else {
		key := s.key(s.revision,"")
		page.Actions = append(page.Actions,
			Action{Label:"Threads",Op:"threads",Key:key},
			Action{Label:"Breakpoints",Op:"breakpoints",Key:s.key(s.revision,"0")},
			Action{Label:"Stop debugger",Op:"stop",Key:key,Confirm:"Terminate the adapter and approved target?"},
			Action{Label: "Configuration and usage", Op: "help"},
		)
		if s.thread >= 0 {
			page.Actions = append(page.Actions,s.threadActions(s.revision,s.thread,s.paused)...)
		}
	}
	if len(s.output) != 0 { page.Text += "\n\nRecent adapter output:\n"+strings.Join(s.output,"\n") }
	return page
}

func (s *omtDebugSession) threadActions(revision,thread int,paused bool) []Action {
	key := s.key(revision,strconv.Itoa(thread))
	if !paused { return []Action{{Label:"Pause thread "+strconv.Itoa(thread),Op:"pause",Key:key}} }
	return []Action{
		{Label:"Stack for thread "+strconv.Itoa(thread),Op:"stack",Key:key},
		{Label:"Continue",Op:"continue",Key:key},
		{Label:"Step over",Op:"next",Key:key},
		{Label:"Step into",Op:"step-in",Key:key},
		{Label:"Step out",Op:"step-out",Key:key},
	}
}

func (s *omtDebugSession) action(ctx context.Context,req Request) (Page,error) {
	id,rest,ok := strings.Cut(req.Key,"|")
	revision,arg,valid := strings.Cut(rest,"|")
	version,err := strconv.Atoi(revision)
	if !ok || !valid || id != s.id || err != nil || (req.Op != "set-breakpoints" && req.Input != "") { return Page{},ErrInvalid }
	select {
	case s.gate <- struct{}{}:
		defer func(){ <-s.gate }()
	default:
		return Page{},errors.New("a debugger action is already running")
	}
	s.mu.Lock()
	last := s.last
	if last.request == req {
		s.mu.Unlock()
		return last.page,last.err
	}
	if s.done || s.revision != version {
		s.mu.Unlock()
		return Page{},errors.New("debugger state changed; refresh before acting")
	}
	paused := s.paused
	s.mu.Unlock()
	actCtx,cancel := context.WithTimeout(ctx,8*time.Second)
	defer cancel()
	switch req.Op {
	case "breakpoints":
		return s.breakpointPage(version,arg)
	case "source":
		return s.sourcePage(arg)
	case "threads", "thread", "stack", "scopes", "variables":
		return s.inspect(actCtx,req.Op,arg,version,paused)
	case "stop", "set-breakpoints", "pause", "continue", "next", "step-in", "step-out":
		return s.control(actCtx,req,arg,version,paused)
	default:
		return Page{},ErrInvalid
	}
}

func (s *omtDebugSession) control(ctx context.Context,req Request,arg string,version int,paused bool) (Page,error) {
	var args any
	command := req.Op
	switch req.Op {
	case "stop":
		if arg != "" { return Page{},ErrInvalid }
		command = "disconnect"
		args = map[string]bool{"terminateDebuggee":true}
	case "set-breakpoints":
		file,ok := s.file(arg)
		lines,valid := omtDebugLines(req.Input)
		if !ok || !valid { return Page{},ErrInvalid }
		breakpoints := make([]map[string]int,len(lines))
		for i,line := range lines { breakpoints[i] = map[string]int{"line":line} }
		command = "setBreakpoints"
		args = map[string]any{"source":map[string]string{"path":omtIntelWorkspace+"/"+file},"breakpoints":breakpoints,"sourceModified":false}
	default:
		thread,err := strconv.Atoi(arg)
		if err != nil || thread < 0 || (req.Op == "pause") == paused { return Page{},ErrInvalid }
		if req.Op == "step-in" { command = "stepIn" }
		if req.Op == "step-out" { command = "stepOut" }
		args = map[string]int{"threadId":thread}
	}
	s.mu.Lock()
	if s.done || s.revision != version { s.mu.Unlock(); return Page{},errors.New("debugger state changed; refresh before acting") }
	s.revision++
	s.mu.Unlock()
	result,err := s.call(ctx,command,args)
	if req.Op == "stop" {
		s.end("Sandbox termination requested.")
		select {
		case <-s.wire.exited:
			s.mu.Lock()
			s.status = "Debugger stopped."
			s.mu.Unlock()
		case <-time.After(time.Second):
		}
		err = nil // A rejected disconnect does not prevent sandbox termination.
	} else if err != nil {
		var rejected omtDebugRejected
		if !errors.As(err,&rejected) { s.end("The debugger did not confirm the action and was stopped; it will not be retried.") }
	} else if req.Op != "set-breakpoints" && req.Op != "pause" {
		s.mu.Lock()
		// A new stopped event can arrive before the command acknowledgement.
		if !s.done && s.revision == version+1 {
			s.paused = false
			s.status = "Running; refresh for the next stop."
		}
		s.mu.Unlock()
	}
	page := s.page()
	if err == nil && req.Op == "set-breakpoints" { page.Text += omtDebugBreakpointReport(result) }
	s.mu.Lock()
	s.last = omtDebugCommandResult{request:req,page:page,err:err}
	s.mu.Unlock()
	return page,err
}

func omtDebugLines(input string) ([]int,bool) {
	if strings.TrimSpace(input) == "-" { return nil,true }
	if len(input) > 256 { return nil,false }
	parts := strings.Split(input,",")
	if len(parts) > 24 { return nil,false }
	lines := make([]int,0,len(parts))
	for _,part := range parts {
		n,err := strconv.Atoi(strings.TrimSpace(part))
		if err != nil || n < 1 || n > 1_000_000 { return nil,false }
		lines = append(lines,n)
	}
	slices.Sort(lines)
	return slices.Compact(lines),true
}

func omtDebugBreakpointReport(data json.RawMessage) string {
	var result struct { Breakpoints []struct { Verified bool `json:"verified"`; Line int `json:"line"`; Message string `json:"message"` } `json:"breakpoints"` }
	if json.Unmarshal(data,&result) != nil { return "\n\nAdapter did not report breakpoint details." }
	if len(result.Breakpoints) == 0 { return "\n\nNo breakpoints reported for this file." }
	var b strings.Builder
	b.WriteString("\n\nBreakpoints:")
	for _,bp := range result.Breakpoints[:min(len(result.Breakpoints),24)] {
		status := "unverified"
		if bp.Verified { status = "verified" }
		fmt.Fprintf(&b,"\nLine %d: %s %s",bp.Line,status,omtIntelText(bp.Message,160,false))
	}
	return b.String()
}

func (s *omtDebugSession) file(arg string) (string,bool) {
	i,err := strconv.Atoi(arg)
	if err != nil || i < 0 || i >= len(s.profile.Files) { return "",false }
	return s.profile.Files[i],true
}

func (s *omtDebugSession) breakpointPage(version int,arg string) (Page,error) {
	offset,err := strconv.Atoi(arg)
	if err != nil || offset < 0 || offset >= len(s.profile.Files) || offset%80 != 0 { return Page{},ErrInvalid }
	page := Page{Text:"Set breakpoints in approved source files. Each submission replaces the breakpoints for that file.",Actions:[]Action{{Label:"Debugger",Op:"open"}}}
	for i,file := range s.profile.Files[offset:min(offset+80,len(s.profile.Files))] {
		page.Actions = append(page.Actions,Action{Label:"Breakpoints: "+omtIntelText(file,160,false),Op:"set-breakpoints",Key:s.key(version,strconv.Itoa(i+offset)),Prompt:"Enter up to 24 comma-separated line numbers (1-based), or - to clear this file.",Confirm:"Replace the breakpoints for this file?"})
	}
	if offset+80 < len(s.profile.Files) {
		page.Actions = append(page.Actions,Action{Label:"More files",Op:"breakpoints",Key:s.key(version,strconv.Itoa(offset+80))})
	}
	return page,nil
}

func (s *omtDebugSession) sourcePage(arg string) (Page,error) {
	index,line,ok := strings.Cut(arg,":")
	file,approved := s.file(index)
	n,err := strconv.Atoi(line)
	if !ok || !approved || err != nil || n < 1 || n > 1_000_000 { return Page{},ErrInvalid }
	text,err := omtLSPSourcePreview(s.snapshot,file,omtLSPPosition{Line:n-1})
	if err != nil { return Page{},err }
	return Page{Text:omtIntelText(file,300,false)+"\n"+text,Actions:[]Action{{Label:"Debugger",Op:"open"}}},nil
}

func (s *omtDebugSession) inspect(ctx context.Context,op,arg string,version int,paused bool) (Page,error) {
	if op != "threads" && op != "thread" && !paused { return Page{},errors.New("pause a thread before inspecting its stack or variables") }
	id := 0
	if op == "threads" {
		if arg != "" { return Page{},ErrInvalid }
	} else {
		var err error
		id,err = strconv.Atoi(arg)
		if err != nil || id < 0 { return Page{},ErrInvalid }
	}
	page := Page{Actions:[]Action{{Label:"Debugger",Op:"open"}}}
	if op == "thread" {
		page.Text = fmt.Sprintf("Thread %d",id)
		page.Actions = append(page.Actions,s.threadActions(version,id,paused)...)
		return page,nil
	}
	var command string
	var args map[string]int
	switch op {
	case "threads": command,args = "threads",map[string]int{}
	case "stack": command,args = "stackTrace",map[string]int{"threadId":id,"startFrame":0,"levels":24}
	case "scopes": command,args = "scopes",map[string]int{"frameId":id}
	case "variables":
		if id == 0 { return Page{},ErrInvalid }
		command,args = "variables",map[string]int{"variablesReference":id,"start":0,"count":32}
	}
	data,err := s.call(ctx,command,args)
	if err != nil {
		var rejected omtDebugRejected
		if !errors.As(err,&rejected) { s.end("Debugger protocol interrupted; debugger stopped.") }
		return Page{},err
	}
	s.mu.Lock()
	current := s.revision
	s.mu.Unlock()
	if current != version { return Page{},errors.New("debugger state changed during inspection; refresh") }
	return s.inspectResult(page,op,version,data)
}

func (s *omtDebugSession) inspectResult(page Page,op string,version int,data json.RawMessage) (Page,error) {
	var b strings.Builder
	add := func(label,op string,id int) {
		if id >= 0 { page.Actions = append(page.Actions,Action{Label:label,Op:op,Key:s.key(version,strconv.Itoa(id))}) }
	}
	var body struct {
		Threads []struct { ID int `json:"id"`; Name string `json:"name"` } `json:"threads"`
		Stack []struct { ID int `json:"id"`; Name string `json:"name"`; Line int `json:"line"`; Source struct { Path string `json:"path"` } `json:"source"` } `json:"stackFrames"`
		Scopes []struct { Name string `json:"name"`; Ref int `json:"variablesReference"` } `json:"scopes"`
		Variables []struct { Name string `json:"name"`; Value string `json:"value"`; Type string `json:"type"`; Ref int `json:"variablesReference"` } `json:"variables"`
		TotalFrames int `json:"totalFrames"`
	}
	if json.Unmarshal(data,&body) != nil { return Page{},errOmtIntelProtocol }
	name := func(s string) string { return omtIntelText(s,120,false) }
	var omitted int
	switch op {
	case "threads":
		b.WriteString("Debugger threads")
		for _,t := range body.Threads[:min(len(body.Threads),32)] {
			label := fmt.Sprintf("%d  %s",t.ID,name(t.Name))
			fmt.Fprintf(&b,"\n%s",label)
			add("Thread "+label,"thread",t.ID)
		}
		omitted = len(body.Threads)-32
	case "stack":
		b.WriteString("Stack frames")
		for _,f := range body.Stack[:min(len(body.Stack),24)] {
			label := name(f.Name)
			file := strings.TrimPrefix(f.Source.Path,omtIntelWorkspace+"/")
			index := slices.Index(s.profile.Files,file)
			if index >= 0 {
				label += fmt.Sprintf("  %s:%d",name(file),f.Line)
				if f.Line > 0 { page.Actions = append(page.Actions,Action{Label:"Source: "+label,Op:"source",Key:s.key(version,fmt.Sprintf("%d:%d",index,f.Line))}) }
			}
			fmt.Fprintf(&b,"\n%s",label)
			add("Scopes: "+label,"scopes",f.ID)
		}
		omitted = max(len(body.Stack),body.TotalFrames)-24
	case "scopes":
		b.WriteString("Variable scopes")
		for _,scope := range body.Scopes[:min(len(body.Scopes),16)] {
			fmt.Fprintf(&b,"\n%s",name(scope.Name))
			if scope.Ref > 0 { add("Variables: "+name(scope.Name),"variables",scope.Ref) }
		}
		omitted = len(body.Scopes)-16
	case "variables":
		b.WriteString("Read-only variables (first 32)")
		for _,v := range body.Variables[:min(len(body.Variables),32)] {
			fmt.Fprintf(&b,"\n%s %s = %s",name(v.Name),name(v.Type),omtIntelText(v.Value,240,false))
			if v.Ref > 0 { add("Expand "+name(v.Name),"variables",v.Ref) }
		}
		omitted = len(body.Variables)-32
	}
	if omitted > 0 { fmt.Fprintf(&b,"\n%d additional entries omitted.",omitted) }
	page.Text = b.String()
	return page,nil
}
