// Package tui is a terminal client of the local v1 API. It never opens a journal.
package tui

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"tuktuk/internal/plan"
)

func ioctl(f *os.File, op uintptr, arg unsafe.Pointer) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, f.Fd(), op, uintptr(arg))
	if errno != 0 {
		return errno
	}
	return nil
}

func dimensions() (int, int, error) {
	var ws [4]uint16
	err := ioctl(os.Stdout, syscall.TIOCGWINSZ, unsafe.Pointer(&ws))
	return min(int(ws[1]), 512), min(int(ws[0]), 256), err
}

func Interactive() bool {
	var state syscall.Termios
	_, _, err := dimensions()
	return err == nil && os.Getenv("TERM") != "dumb" && ioctl(os.Stdin, syscall.TCGETS, unsafe.Pointer(&state)) == nil
}

// ReadAPIKey accepts a single line from a pipe or a non-echoing terminal.
func ReadAPIKey() (key string, err error) {
	var saved syscall.Termios
	if err := ioctl(os.Stdin, syscall.TCGETS, unsafe.Pointer(&saved)); errors.Is(err, syscall.ENOTTY) {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, (16<<10)+3))
		if err != nil {
			return "", err
		}
		return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
	} else if err != nil {
		return "", err
	}
	in, err := os.OpenFile("/proc/self/fd/0", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return "", err
	}
	defer in.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGTSTP)
	defer stop()
	defer context.AfterFunc(ctx, func() { in.Close() })()
	hidden := saved
	hidden.Lflag &^= syscall.ECHO | syscall.ECHONL
	if err := ioctl(os.Stdin, syscall.TCSETS, unsafe.Pointer(&hidden)); err != nil {
		return "", err
	}
	defer func() {
		err = errors.Join(err, ioctl(os.Stdin, syscall.TCSETS, unsafe.Pointer(&saved)))
		io.WriteString(os.Stderr, "\n")
	}()
	io.WriteString(os.Stderr, "API key (hidden, saved in private models.json): ")
	line, err := bufio.NewReader(in).ReadSlice('\n')
	if err != nil || ctx.Err() != nil {
		return "", errors.New("API key entry cancelled")
	}
	if len(line) >= 4096 { // Linux canonical input may have discarded bytes.
		return "", errors.New("key too long for terminal input; pipe it on stdin")
	}
	return string(line[:len(line)-1]), nil
}

// Run owns the controlling terminal until exit. External interrupts and POSIX
// suspend requests leave through the same cleanup path as a normal quit.
func Run(url, secret string, send Sender) (err error) {
	var saved syscall.Termios
	if ioctl(os.Stdin, syscall.TCGETS, unsafe.Pointer(&saved)) != nil || os.Getenv("TERM") == "dumb" {
		return errors.New("tuktuk tui requires an interactive terminal")
	}
	width, height, err := dimensions()
	if err != nil {
		return errors.New("tuktuk tui requires terminal output")
	}
	// A separate pollable descriptor lets Close interrupt the input reader
	// without changing the shell's descriptor flags.
	in, err := os.OpenFile("/proc/self/fd/0", os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return err
	}
	defer in.Close()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGTSTP)
	defer stop()
	resize := make(chan os.Signal, 1)
	signal.Notify(resize, syscall.SIGWINCH)
	defer signal.Stop(resize)
	raw := saved
	raw.Lflag &^= syscall.ICANON | syscall.ECHO | syscall.IEXTEN | syscall.ISIG
	raw.Iflag &^= syscall.IXON | syscall.ICRNL | syscall.INLCR | syscall.IGNCR | syscall.ISTRIP
	raw.Cc[syscall.VMIN], raw.Cc[syscall.VTIME] = 1, 0
	if err = ioctl(os.Stdin, syscall.TCSETS, unsafe.Pointer(&raw)); err != nil {
		return err
	}
	// Mouse reporting also takes button presses away from native text selection.
	enter, leave := "\x1b[?1049h\x1b[?25l\x1b[?2004h", "\x1b[?2004l\x1b[?25h\x1b[?1049l"
	if os.Getenv("TUKTUK_MOUSE") == "1" {
		enter += "\x1b[?1006h\x1b[?1000h"
		leave = "\x1b[?1000l\x1b[?1006l" + leave
	}
	defer func() {
		_, reset := io.WriteString(os.Stdout, "\x1b[0m"+leave)
		err = errors.Join(err, reset, ioctl(os.Stdin, syscall.TCSETS, unsafe.Pointer(&saved)))
	}()
	if _, err = io.WriteString(os.Stdout, enter); err != nil {
		return err
	}
	keys := make(chan key, 16)
	go readKeys(ctx, in, keys)
	_, plain := os.LookupEnv("NO_COLOR")
	a := console{api: api{url, secret, send}, width: width, height: height, plain: plain}
	return a.loop(ctx, keys, resize, os.Stdout)
}

type key struct{ name, text string }

func readKeys(ctx context.Context, in *os.File, keys chan<- key) {
	defer close(keys)
	r := bufio.NewReader(in)
	for {
		ch, _, err := r.ReadRune()
		if err != nil {
			return
		}
		k := key{name: string(ch)}
		switch ch {
		case '\x1b':
			in.SetReadDeadline(time.Now().Add(60 * time.Millisecond))
			seq := escape(r)
			if seq == "[M" {
				// Older terminals can ignore 1006 and emit an X10 mouse
				// event instead. Its three data bytes must not become keys.
				r.Discard(3)
			}
			in.SetReadDeadline(time.Time{})
			if seq == "[200~" {
				k, err = paste(r)
				if err != nil {
					return
				}
			} else {
				k.name = escapeKey(seq)
			}
		case '\r':
			k.name = "enter"
		case '\n':
			k.name = "newline" // Ctrl-J; raw carriage return remains Enter.
		case '\x7f', '\b':
			k.name = "backspace"
		default:
			if ch >= ' ' {
				k.text = k.name
			}
		}
		if k.name == "" {
			continue
		}
		select {
		case keys <- k:
		case <-ctx.Done():
			return
		}
	}
}

var sequences = map[string]string{
	"": "esc", "[A": "up", "[B": "down", "[C": "right", "[D": "left",
	"OA": "up", "OB": "down", "OC": "right", "OD": "left",
	"[5~": "pgup", "[6~": "pgdn", "[Z": "backtab", "[3~": "delete",
	"[H": "home", "[1~": "home", "OH": "home",
	"[F": "end", "[4~": "end", "OF": "end",
	"OQ": "f2", "[12~": "f2", "OS": "f4", "[14~": "f4",
	"[1;3A": "history-up", "[1;3B": "history-down",
	"[1;5C": "word-right", "[1;5D": "word-left",
	"[1;5H": "scroll-top", "[1;5F": "scroll-bottom",
	"\r": "newline", "\n": "newline", "[13;2u": "newline", "[27;2;13~": "newline",
	"[13;3u": "newline", "[27;3;13~": "newline",
}

func escapeKey(seq string) string {
	if len(seq) > 6 && strings.HasPrefix(seq, "[<") && strings.HasSuffix(seq, "M") {
		button, coords, ok := strings.Cut(seq[2:len(seq)-1], ";")
		x, y, hasY := strings.Cut(coords, ";")
		if ok && hasY && mouseCoordinate(x) && mouseCoordinate(y) {
			switch button {
			case "64":
				return "wheel-up"
			case "65":
				return "wheel-down"
			}
		}
	}
	return sequences[seq]
}

func mouseCoordinate(s string) bool {
	if len(s) == 0 || s[0] == '0' {
		return false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func escape(r *bufio.Reader) string {
	first, err := r.Peek(1)
	if err != nil {
		return ""
	}
	switch first[0] {
	case '\r', '\n':
		// Alt-Enter is a single editing event, never Esc followed by send.
		r.Discard(1)
		return string(first[0])
	case '[', 'O':
	default:
		return ""
	}
	var seq [32]byte
	for i := range seq {
		b, err := r.ReadByte()
		if err != nil {
			return "?"
		}
		seq[i] = b
		if i != 0 && b >= 0x40 && b <= 0x7e {
			return string(seq[:i+1])
		}
	}
	return "?"
}

// A paste is one data event, never a stream of shortcuts or confirmations.
// Drain an oversized paste all the way through its terminator.
func paste(r *bufio.Reader) (key, error) {
	const end = "\x1b[201~"
	var b strings.Builder
	for {
		c, err := r.ReadByte()
		if err != nil {
			return key{}, err
		}
		if c == end[0] {
			if rest, _ := r.Peek(len(end) - 1); string(rest) == end[1:] {
				r.Discard(len(rest))
				if b.Len() > plan.MaxInput {
					return key{name: "oversize"}, nil
				}
				return key{name: "paste", text: b.String()}, nil
			}
		}
		if b.Len() <= plan.MaxInput {
			b.WriteByte(c)
		}
	}
}
