package tui

import (
	"io"
	"strconv"
	"strings"
	"testing"

	"tuktuk/internal/model"
)

func benchmarkChat(turns int) *console {
	a := &console{height: 30, width: 100}
	a.chat.target = destination{account: "work", name: "model-0", mode: "local", binding: strings.Repeat("a", 64)}
	for i := range turns {
		a.chat.messages = append(a.chat.messages, "Review "+strconv.Itoa(i)+": Compare the tradeoffs in the previous result.",
			"## Analysis\n- A local cache avoids repeated work.\n- Keep authority checks on the request path.\n\n> Keep the preview visible during review.\n\n```go\nreturn result, nil\n```")
	}
	a.openChat()
	return a
}

func BenchmarkTerminalRender(b *testing.B) {
	for _, turns := range []int{2, 90} {
		b.Run("turns="+strconv.Itoa(turns), func(b *testing.B) {
			for _, task := range []string{"typing", "scroll", "idle"} {
				b.Run(task, func(b *testing.B) {
					a := benchmarkChat(turns)
					if task == "scroll" && a.maxScroll() == 0 {
						b.Fatal("benchmark history must exceed one screen")
					}
					if err := a.draw(io.Discard); err != nil {
						b.Fatal(err)
					}
					b.ReportAllocs()
					for b.Loop() {
						switch task {
						case "typing":
							if a.chat.draft == "" {
								a.handle(key{name: "x", text: "x"})
							} else {
								a.handle(key{name: "backspace"})
							}
						case "scroll":
							if a.scroll == 0 {
								a.handle(key{name: "pgdn"})
							} else {
								a.handle(key{name: "pgup"})
							}
						}
						if err := a.draw(io.Discard); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		})
	}
	b.Run("history-reflow", func(b *testing.B) {
		a := benchmarkChat(90)
		b.ReportAllocs()
		for b.Loop() {
			a.width = 172 - a.width // Alternate 72 and 100 columns.
			a.previous = nil
			a.rebuild()
			if err := a.draw(io.Discard); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("streaming", func(b *testing.B) {
		a := benchmarkChat(90)
		src := strings.Repeat("## API Response\n- Process **ready**; store `user_id` for 東京.\n> Verify the latest connection.\n\n```go\nreturn result, nil\n```\n\n", 65)
		var samples []string
		end, i := 0, 0
		for line := range strings.Lines(src) {
			end += len(line)
			if i%5 == 0 {
				samples = append(samples, src[:end])
			}
			i++
		}
		if len(samples[len(samples)-1]) != len(src) {
			samples = append(samples, src)
		}

		b.ReportAllocs()
		for b.Loop() {
			for _, text := range samples {
				a.chat.partial = text
				a.transcript()
				if err := a.draw(io.Discard); err != nil {
					b.Fatal(err)
				}
			}
			a.chat.partial = ""
			a.transcript()
		}
	})
	for _, task := range []string{"navigate", "open", "filter"} {
		name := "warm-model-picker"
		if task != "navigate" {
			name += "-" + task
		}
		b.Run(name, func(b *testing.B) {
			a := benchmarkChat(90)
			account := model.Account{Account: "work", Mode: "local", Status: "ready", Binding: strings.Repeat("a", 64)}
			for i := range 180 {
				account.Models = append(account.Models, "model-"+strconv.Itoa(i))
			}
			a.showModels([]model.Account{account})
			b.ReportAllocs()
			for b.Loop() {
				switch task {
				case "navigate":
					a.handle(key{name: "down"})
				case "open":
					a.handle(key{name: "esc"})
					a.handle(key{name: "\x10"})
				case "filter":
					if a.filter == "" {
						a.handle(key{name: "paste", text: "model-11"})
					} else {
						a.handle(key{name: "\x15"})
					}
				}
				if err := a.draw(io.Discard); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
