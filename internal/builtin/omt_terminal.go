package builtin

import (
	"context"
	"crypto/rand"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"tuktuk/internal/home"
)

var terminalPlugin = Plugin{
	ID: "omt-terminal", Title: "Isolated terminal", Permission: "isolated-terminal-v1",
	Description: "Run explicitly reviewed commands, services, and interactive shell input in an operator-configured offline rootless Podman sandbox. No server shell, host mounts, or port forwarding.",
	Open: func(ctx context.Context, host Host, req Request) (Page, error) {
		return openOMTRuntime(ctx, host, req, omtTerminal)
	},
	SetEnabled: func(host Host, enabled bool) { setOMTRuntimeEnabled(host.Root, omtTerminal, enabled) },
}

type omtRuntimeScope uint8

const (
	omtTerminal omtRuntimeScope = iota
	omtEval

	omtRuntimePodman   = "/usr/bin/podman"
	omtRuntimeFile     = "omt-runtime.json"
	omtRuntimeLifetime = 5 * time.Minute
	omtRuntimeCleanup  = 8 * time.Second
	omtRuntimeReview   = 2 * time.Minute
	omtRuntimeMaxLive  = 4
	omtRuntimeMaxJobs  = 12
	omtRuntimeMaxDraft = 32
	omtRuntimeMaxLog   = 8 << 10
)

const omtRuntimeSetup = `Administrator setup: run TukTuk unprivileged on Linux with local /usr/bin/podman, rootless subordinate UID/GID ranges, and delegated cgroup v2 CPU, memory, and PID controllers. Preload trusted minimal images into that account's local Podman store. In the TukTuk home, create an owner-only (0600 or 0400) omt-runtime.json with "terminal_image" and/or "eval_image" set to the full lowercase sha256: image IDs, not tags. The terminal image needs /bin/sh for interactive use; the eval image needs python3 and node on the standard PATH. No images are pulled by TukTuk.

Containers are offline, have no workspace or host data mounts or inherited environment, and are removed after use. Each gets ½ CPU, 256 MiB RAM without swap, 32 tasks, 32 MiB temporary storage, and at most 5 minutes. Four active containers are shared between the tools. The last 8 KiB of output per job are retained in server memory only. The private host Podman account can inspect the live container and its initial command arguments; do not enter credentials. Sessions and output are not recovered after a server restart.`

var omtRuntimeImage = regexp.MustCompile(`^sha256:[a-f0-9]{64}$`)

type omtRuntimeConfig struct {
	Terminal string `json:"terminal_image"`
	Eval     string `json:"eval_image"`
}

func omtRuntimeConfigured(root *os.Root, scope omtRuntimeScope) (string, error) {
	data, err := home.ReadPrivateConfig(root, omtRuntimeFile)
	if err != nil {
		return "", errors.New("install a readable, owner-only " + omtRuntimeFile)
	}
	var config omtRuntimeConfig
	if json.Unmarshal(data, &config, json.RejectUnknownMembers(true)) != nil {
		return "", errors.New("invalid " + omtRuntimeFile)
	}
	image := config.Terminal
	if scope == omtEval {
		image = config.Eval
	}
	if !omtRuntimeImage.MatchString(image) {
		field := "terminal_image"
		if scope == omtEval {
			field = "eval_image"
		}
		return "", errors.New("configure " + field + " with a full local sha256: image ID")
	}
	return validateRuntimeImage(image)
}

func validateRuntimeImage(image string) (string, error) {
	if os.Geteuid() == 0 {
		return "", errors.New("rootful execution is not supported")
	}
	if info, err := os.Stat(omtRuntimePodman); err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 || info.Mode()&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return "", errors.New("local rootless Podman is unavailable")
	}
	if _, err := os.Stat("/sys/fs/cgroup/cgroup.controllers"); err != nil {
		return "", errors.New("cgroup v2 is required")
	}
	return image, nil
}

type omtRuntimeState struct {
	enabled   [2]bool
	jobs      map[string]*omtRuntimeJob
	approvals map[string]*omtRuntimeApproval
}

var omtRuntimeHomes = struct {
	sync.Mutex
	state map[*os.Root]*omtRuntimeState
}{state: make(map[*os.Root]*omtRuntimeState)}

type omtRuntimeJob struct {
	id, image, kind string
	scope           omtRuntimeScope
	cancel          context.CancelFunc
	input           chan string
	output          omtRuntimeOutput
	started         time.Time
	revision        uint64
	status          string
	stopping        bool
	hidden          bool
}

type omtRuntimeApproval struct {
	scope        omtRuntimeScope
	until        time.Time
	job, kind    string
	image, input string
	argv         []string
	revision     uint64
	applied      bool
}

func setOMTRuntimeEnabled(root *os.Root, scope omtRuntimeScope, enabled bool) {
	omtRuntimeHomes.Lock()
	defer omtRuntimeHomes.Unlock()
	state := omtRuntimeHomes.state[root]
	if state == nil {
		if !enabled {
			return
		}
		state = &omtRuntimeState{jobs: make(map[string]*omtRuntimeJob), approvals: make(map[string]*omtRuntimeApproval)}
		omtRuntimeHomes.state[root] = state
	}
	state.enabled[scope] = enabled
	if enabled {
		return
	}
	for id, approval := range state.approvals {
		if approval.scope == scope {
			delete(state.approvals, id)
		}
	}
	for id, job := range state.jobs {
		if job.scope != scope {
			continue
		}
		if job.cancel == nil {
			delete(state.jobs, id)
		} else {
			job.hidden, job.stopping = true, true
			job.cancel()
		}
	}
	omtRuntimeDropHome(root, state)
}

// Caller holds omtRuntimeHomes.
func omtRuntimeDropHome(root *os.Root, state *omtRuntimeState) {
	if !state.enabled[omtTerminal] && !state.enabled[omtEval] && len(state.jobs) == 0 {
		delete(omtRuntimeHomes.state, root)
	}
}

func openOMTRuntime(ctx context.Context, host Host, req Request, scope omtRuntimeScope) (Page, error) {
	var image string
	var configErr error
	switch req.Op {
	case "", "open", "prepare-job", "prepare-service", "prepare-shell", "prepare-eval", "prepare-input", "prepare-interrupt", "apply":
		image, configErr = omtRuntimeConfigured(host.Root, scope)
	}
	if err := ctx.Err(); err != nil {
		return Page{}, err
	}
	omtRuntimeHomes.Lock()
	defer omtRuntimeHomes.Unlock()
	state := omtRuntimeHomes.state[host.Root]
	if state == nil || !state.enabled[scope] {
		return Page{}, ErrDisabled
	}
	return state.run(host.Root, scope, req, image, configErr)
}

func (state *omtRuntimeState) run(root *os.Root, scope omtRuntimeScope, req Request, image string, configErr error) (Page, error) {
	if req.Op == "open" || req.Op == "" {
		if req.Key != "" || req.Input != "" {
			return Page{}, ErrInvalid
		}
		return state.homePage(scope, image, configErr), nil
	}
	if req.Op == "apply" && req.Key != "" && req.Input == "" {
		return state.apply(root, scope, req.Key, image, configErr)
	}

	approval := omtRuntimeApproval{scope: scope, image: image}
	var evidence string
	switch req.Op {
	case "prepare-job", "prepare-service", "prepare-shell", "prepare-eval":
		switch req.Op {
		case "prepare-eval":
			if scope != omtEval || req.Input != "" {
				return Page{}, ErrInvalid
			}
			approval.kind = req.Key
			approval.argv = omtRuntimeEvalArgs(req.Key)
			if approval.argv == nil {
				return Page{}, ErrInvalid
			}
			evidence = "Start a persistent " + req.Key + " interpreter."
		case "prepare-shell":
			if scope != omtTerminal || req.Key != "" || req.Input != "" {
				return Page{}, ErrInvalid
			}
			approval.kind, approval.argv = "shell", []string{"/bin/sh", "-i"}
			evidence = `Start the interactive ["/bin/sh","-i"] shell.`
		default:
			if scope != omtTerminal || req.Key != "" {
				return Page{}, ErrInvalid
			}
			var err error
			approval.argv, err = omtRuntimeParseArgv(req.Input)
			if err != nil {
				return Page{}, err
			}
			approval.kind = strings.TrimPrefix(req.Op, "prepare-")
			argv, err := json.Marshal(approval.argv)
			if err != nil {
				return Page{}, ErrInvalid
			}
			evidence = "Start " + approval.kind + " with argv:\n" + omtRuntimeDisplay(string(argv))
		}
		if configErr != nil {
			return Page{}, configErr
		}
		evidence += "\n\nLocal image: " + image + "\nNo host access or network. Maximum lifetime: 5 minutes."
	case "view", "prepare-input", "prepare-interrupt", "prepare-stop":
		job := state.job(scope, req.Key)
		if job == nil {
			return Page{}, errors.New("job not found; it may have expired or been removed")
		}
		if req.Op == "view" {
			if req.Input != "" {
				return Page{}, ErrInvalid
			}
			return job.page(), nil
		}
		if job.cancel == nil || job.stopping {
			return Page{}, errors.New("job no longer accepts actions")
		}
		approval.job, approval.revision = job.id, job.revision
		if req.Op == "prepare-stop" {
			if req.Input != "" {
				return Page{}, ErrInvalid
			}
			approval.kind = "stop"
			evidence = "Stop and remove this entire sandbox, including its child processes: " + job.id
			break
		}
		if configErr != nil {
			return Page{}, configErr
		}
		if job.input == nil || job.image != image {
			return Page{}, errors.New("stdin unavailable or job image is no longer authorized")
		}
		approval.kind = "input"
		if req.Op == "prepare-interrupt" {
			if job.kind != "shell" || req.Input != "" {
				return Page{}, ErrInvalid
			}
			approval.input = "\x03"
			evidence = "Send Ctrl+C to the sandbox terminal " + job.id
		} else {
			var err error
			approval.input, err = omtRuntimeFormatInput(job.kind, req.Input)
			if err != nil {
				return Page{}, err
			}
			evidence = "Send to " + job.kind + " sandbox " + job.id + ":\n\n" + strconv.Quote(req.Input)
		}
	default:
		return Page{}, ErrInvalid
	}
	return state.preview(approval, evidence)
}

func (state *omtRuntimeState) job(scope omtRuntimeScope, id string) *omtRuntimeJob {
	if job := state.jobs[id]; job != nil && job.scope == scope && !job.hidden {
		return job
	}
	return nil
}

func (state *omtRuntimeState) preview(approval omtRuntimeApproval, evidence string) (Page, error) {
	now := time.Now()
	for id, previous := range state.approvals {
		if !now.Before(previous.until) {
			delete(state.approvals, id)
		}
	}
	if len(state.approvals) >= omtRuntimeMaxDraft {
		var oldest string
		for id, previous := range state.approvals {
			if previous.applied && (oldest == "" || previous.until.Before(state.approvals[oldest].until)) {
				oldest = id
			}
		}
		if oldest == "" {
			return Page{}, errors.New("too many pending runtime approvals; wait for a review to expire")
		}
		delete(state.approvals, oldest)
	}
	token := rand.Text()
	approval.until = now.Add(omtRuntimeReview)
	state.approvals[token] = &approval
	back := Action{Label: "Cancel · runtime home", Op: "open"}
	if approval.job != "" {
		back = Action{Label: "Cancel · job", Op: "view", Key: approval.job}
	}
	return Page{Text: evidence, Actions: []Action{
		{Label: "Approve sandbox action", Op: "apply", Key: token, Confirm: "Apply this exact action once? This review expires after two minutes."},
		back,
	}}, nil
}

func (state *omtRuntimeState) apply(root *os.Root, scope omtRuntimeScope, token, image string, configErr error) (Page, error) {
	approval := state.approvals[token]
	if approval == nil || approval.scope != scope || !time.Now().Before(approval.until) {
		return Page{}, errors.New("review missing or expired; prepare the action again")
	}
	if approval.applied {
		if job := state.job(scope, approval.job); job != nil {
			return job.appliedPage(approval.kind), nil
		}
		return Page{Text: "Action already accepted; the job is no longer retained.", Actions: []Action{{Label: "Runtime home", Op: "open"}}}, nil
	}
	if approval.kind != "stop" && (configErr != nil || image != approval.image) {
		return Page{}, errors.New("sandbox configuration changed; review the action again")
	}
	if approval.job == "" {
		var err error
		approval.job, err = state.start(root, approval)
		if err != nil {
			return Page{}, err
		}
	} else {
		job := state.job(scope, approval.job)
		if job == nil || job.cancel == nil || job.stopping || job.revision != approval.revision {
			return Page{}, errors.New("job changed; refresh it and review the action again")
		}
		if approval.kind == "stop" {
			job.stopping = true
			job.status = "Stop requested; cleaning up"
			job.cancel()
		} else {
			select {
			case job.input <- approval.input:
			default:
				return Page{}, errors.New("stdin is busy; wait for the previous input or stop the job")
			}
		}
		job.revision++
	}
	approval.applied, approval.input, approval.argv = true, "", nil
	return state.jobs[approval.job].appliedPage(approval.kind), nil
}

func (state *omtRuntimeState) homePage(scope omtRuntimeScope, image string, configErr error) Page {
	page := Page{}
	var text strings.Builder
	if scope == omtTerminal {
		text.WriteString("Isolated terminal\n\nStart an offline command or a foreground service using its exact JSON argument vector, for example [\"echo\",\"Hello\"]. Open a shell for an interactive PTY; send input a line at a time and refresh output. Services stay active when you leave the page, but ports are never published. Inspect or stop the same jobs from either client.\n\n")
	} else {
		text.WriteString("Isolated Python and JavaScript eval\n\nStart an interpreter, then send cells to it and refresh output. Variables persist in that session. Expressions print their results; use print or console.log for output from statements. Sessions do not accept interactive stdin from inside a cell.\n\n")
	}
	if configErr != nil {
		fmt.Fprintf(&text, "Locked: %s.\n\n", configErr)
	} else {
		fmt.Fprintf(&text, "Configured local image: %s\n\n", image)
		if scope == omtTerminal {
			page.Actions = append(page.Actions,
				Action{Label: "Open interactive shell", Op: "prepare-shell"},
				Action{Label: "Run command job", Op: "prepare-job", Prompt: `Command argv as JSON (e.g. ["ls","-la"])`},
				Action{Label: "Start foreground service", Op: "prepare-service", Prompt: `Foreground service argv as JSON (not exposed to the network)`},
			)
		} else {
			page.Actions = append(page.Actions,
				Action{Label: "New Python session", Op: "prepare-eval", Key: "python"},
				Action{Label: "New JavaScript session", Op: "prepare-eval", Key: "javascript"},
			)
		}
	}
	var jobs []*omtRuntimeJob
	for _, job := range state.jobs {
		if job.scope == scope && !job.hidden {
			jobs = append(jobs, job)
		}
	}
	slices.SortFunc(jobs, func(a, b *omtRuntimeJob) int { return b.started.Compare(a.started) })
	for _, job := range jobs {
		fmt.Fprintf(&text, "%s %s — %s\n", job.kind, job.id, job.status)
		page.Actions = append(page.Actions, Action{Label: job.kind + " " + job.id, Op: "view", Key: job.id})
	}
	if len(jobs) != 0 {
		text.WriteByte('\n')
	}
	text.WriteString(omtRuntimeSetup)
	page.Text = text.String()
	return page
}

func (job *omtRuntimeJob) appliedPage(kind string) Page {
	page := job.page()
	if kind == "input" {
		page.Text = "Input accepted for delivery (not confirmation of execution).\n\n" + page.Text
	}
	return page
}

func (job *omtRuntimeJob) page() Page {
	var text strings.Builder
	fmt.Fprintf(&text, "%s %s\n%s\nImage: %s\n\n", job.kind, job.id, job.status, job.image)
	output, truncated := job.output.snapshot()
	if truncated {
		text.WriteString("[Earlier output omitted]\n")
	}
	if output == "" {
		text.WriteString("[No output yet]")
	} else {
		text.WriteString(omtRuntimeDisplay(output))
	}
	actions := []Action{{Label: "Refresh output", Op: "view", Key: job.id}, {Label: "Runtime home", Op: "open"}}
	if job.cancel != nil && !job.stopping {
		if job.input != nil {
			input := Action{Label: "Send terminal line", Op: "prepare-input", Key: job.id, Prompt: "One line of terminal input (2048 bytes max). Empty input presses Enter."}
			if job.scope == omtEval {
				input.Label, input.Prompt = "Evaluate cell", "Python or JavaScript source for this session (4096 bytes max)."
			}
			actions = append(actions, input)
			if job.kind == "shell" {
				actions = append(actions, Action{Label: "Send Ctrl+C", Op: "prepare-interrupt", Key: job.id})
			}
		}
		actions = append(actions, Action{Label: "Stop sandbox", Op: "prepare-stop", Key: job.id})
	}
	return Page{Text: text.String(), Actions: actions}
}

func omtRuntimeParseArgv(input string) ([]string, error) {
	var raw []*string
	if len(input) > 4096 || json.Unmarshal([]byte(input), &raw) != nil || len(raw) == 0 || len(raw) > 32 || raw[0] == nil || *raw[0] == "" || (*raw[0])[0] == '-' {
		return nil, errors.New("enter a JSON array of 1–32 arguments (4096 bytes max), starting with the executable")
	}
	argv := make([]string, len(raw))
	for i, arg := range raw {
		if arg == nil || strings.ContainsRune(*arg, '\x00') {
			return nil, errors.New("arguments must be strings without NUL bytes")
		}
		argv[i] = *arg
	}
	return argv, nil
}

func omtRuntimeFormatInput(kind, input string) (string, error) {
	if !utf8.ValidString(input) || strings.ContainsRune(input, '\x00') {
		return "", ErrInvalid
	}
	if kind != "shell" {
		return omtRuntimeEvalCell(input)
	}
	if len(input) > 2048 || strings.ContainsFunc(input, func(r rune) bool { return r != '\t' && unicode.IsControl(r) }) {
		return "", errors.New("send one line of terminal input (2048 bytes max) without control characters")
	}
	return input + "\n", nil
}

func omtRuntimePodmanArgs(job *omtRuntimeJob, argv []string) []string {
	lifetime := omtRuntimeLifetime
	if job.kind == "benchmark" {
		lifetime = 5 * time.Second
	}
	args := []string{"--remote=false", "--log-level=error", "--events-backend=none", "--cgroup-manager=systemd", "--default-mounts-file=/dev/null", "run",
		"--name=" + job.id, "--rm", "--pull=never", "--entrypoint=", "--image-volume=ignore", "--no-healthcheck", "--restart=no",
		"--network=none", "--dns=none", "--no-hosts", "--http-proxy=false", "--env-host=false", "--unsetenv-all", "--sdnotify=ignore",
		"--env=PATH=/usr/local/bin:/usr/bin:/bin", "--env=HOME=/tmp", "--env=TERM=dumb", "--env=LANG=C.UTF-8",
		"--pid=private", "--ipc=private", "--uts=private", "--cgroupns=private", "--cgroups=enabled",
		"--userns=auto:size=8192", "--user=1000:1000", "--privileged=false", "--cap-drop=ALL", "--security-opt=no-new-privileges", "--systemd=false",
		"--read-only=true", "--read-only-tmpfs=false", "--workdir=/tmp", "--tmpfs=/tmp:rw,nodev,nosuid,noexec,size=32m,mode=1777",
		// Use explicit v2 controls: the OCI runtime must apply them or fail to launch.
		"--cgroup-conf=cpu.max=50000 100000", "--cgroup-conf=memory.max=268435456", "--cgroup-conf=memory.swap.max=0",
		"--pids-limit=32", "--cgroup-conf=pids.max=32", "--ulimit=nofile=256:256", "--ulimit=core=0:0",
		"--timeout=" + strconv.Itoa(int(lifetime.Seconds())), "--log-driver=none", "--sig-proxy=false", "--detach-keys=",
	}
	if job.input != nil || job.kind == "benchmark" {
		args = append(args, "--interactive")
	}
	if job.kind == "shell" {
		args = append(args, "--tty")
	}
	args = append(args, job.image)
	return append(args, argv...)
}

func omtRuntimeCommand(ctx context.Context, args ...string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, omtRuntimePodman, args...)
	base, _ := os.UserHomeDir()
	runtimeDir := "/run/user/" + strconv.Itoa(os.Geteuid())
	cmd.Dir = "/"
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + base, "XDG_RUNTIME_DIR=" + runtimeDir,
		"DBUS_SESSION_BUS_ADDRESS=unix:path=" + runtimeDir + "/bus", "CONTAINERS_CONF=/dev/null"}
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func (state *omtRuntimeState) start(root *os.Root, approval *omtRuntimeApproval) (string, error) {
	live := 0
	var oldest *omtRuntimeJob
	for _, job := range state.jobs {
		if job.cancel != nil {
			live++
		} else if oldest == nil || job.started.Before(oldest.started) {
			oldest = job
		}
	}
	if live >= omtRuntimeMaxLive {
		return "", errors.New("runtime limit reached; stop a sandbox or wait for a job to finish")
	}
	if len(state.jobs) >= omtRuntimeMaxJobs {
		delete(state.jobs, oldest.id)
	}
	ctx, cancel := context.WithTimeout(context.Background(), omtRuntimeLifetime)
	job := &omtRuntimeJob{id: "tuktuk-omt-" + strings.ToLower(rand.Text()), image: approval.image, scope: approval.scope,
		kind: approval.kind, cancel: cancel, started: time.Now(), status: "Active (starting or running)"}
	if job.kind == "shell" || job.scope == omtEval {
		job.input = make(chan string, 1)
	}
	state.jobs[job.id] = job
	go state.execute(ctx, root, job, approval.argv)
	return job.id, nil
}

func (state *omtRuntimeState) execute(ctx context.Context, root *os.Root, job *omtRuntimeJob, argv []string) {
	cmd := omtRuntimeCommand(ctx, omtRuntimePodmanArgs(job, argv)...)
	cmd.Stdout, cmd.Stderr = &job.output, &job.output
	var stdin io.WriteCloser
	var err error
	if job.input != nil {
		stdin, err = cmd.StdinPipe()
	}
	if err == nil {
		err = cmd.Start()
	}
	started := err == nil
	var inputDone chan struct{}
	if started {
		done := make(chan struct{})
		if stdin != nil {
			inputDone = make(chan struct{})
			go func() {
				defer close(inputDone)
				defer stdin.Close()
				for {
					select {
					case <-done:
						return
					case <-ctx.Done():
						return
					case value := <-job.input:
						if ctx.Err() != nil {
							return
						}
						if _, err := io.WriteString(stdin, value); err != nil {
							return
						}
					}
				}
			}()
		}
		err = cmd.Wait()
		close(done)
	}
	status := "Exited successfully"
	var exit *exec.ExitError
	switch {
	case errors.Is(ctx.Err(), context.Canceled):
		status = "Stopped"
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		status = "Time limit reached"
	case errors.As(err, &exit):
		status = fmt.Sprintf("Exited with status %d", exit.ExitCode())
	case err != nil:
		status = "Sandbox launcher failed"
	}
	omtRuntimeHomes.Lock()
	job.stopping, job.status = true, status
	if started {
		job.status += "; removing sandbox"
	}
	omtRuntimeHomes.Unlock()
	if inputDone != nil {
		<-inputDone
	}
	select {
	case <-job.input:
	default:
	}
	if started {
		cleanup, cancel := context.WithTimeout(context.Background(), omtRuntimeCleanup)
		err = omtRuntimeCommand(cleanup, "--remote=false", "--events-backend=none", "--cgroup-manager=systemd",
			"rm", "--force", "--ignore", "--time=0", job.id).Run()
		cancel()
		if err != nil {
			omtRuntimeHomes.Lock()
			job.status, job.stopping = status+"; cleanup unverified (the container has its own time limit)", true
			omtRuntimeHomes.Unlock()
			// Keep the resource slot reserved until the independent container timeout.
			time.Sleep(omtRuntimeLifetime)
			status += "; cleanup could not be verified"
		}
	}
	omtRuntimeHomes.Lock()
	defer omtRuntimeHomes.Unlock()
	job.cancel()
	job.cancel, job.status = nil, status
	if job.hidden {
		delete(state.jobs, job.id)
		omtRuntimeDropHome(root, state)
	}
}

type omtRuntimeOutput struct {
	sync.Mutex
	buf     [omtRuntimeMaxLog]byte
	end     int
	written int
}

func (o *omtRuntimeOutput) Write(data []byte) (int, error) {
	o.Lock()
	defer o.Unlock()
	n := len(data)
	o.written = min(len(o.buf)+1, o.written+n)
	if n >= len(o.buf) {
		copy(o.buf[:], data[n-len(o.buf):])
		o.end = 0
		return n, nil
	}
	first := copy(o.buf[o.end:], data)
	copy(o.buf[:], data[first:])
	o.end = (o.end + n) % len(o.buf)
	return n, nil
}

func (o *omtRuntimeOutput) snapshot() (string, bool) {
	o.Lock()
	defer o.Unlock()
	if o.written <= len(o.buf) && o.end != 0 {
		return string(o.buf[:o.end]), false
	}
	if o.written == 0 {
		return "", false
	}
	return string(o.buf[o.end:]) + string(o.buf[:o.end]), o.written > len(o.buf)
}

// Renderer text must never turn sandbox output into terminal commands or bidi controls.
func omtRuntimeDisplay(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\r':
			return -1
		case r == '\n' || r == '\t':
			return r
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return '\ufffd'
		default:
			return r
		}
	}, s)
}
