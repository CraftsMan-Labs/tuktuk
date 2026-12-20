// Package builtin contains trusted operator tools compiled into TukTuk.
// Imported inspector packages cannot register or invoke these handlers.
package builtin

import (
	"context"
	"os"

	"tuktuk/internal/engine"
)

type Host struct {
	Root   *os.Root
	Engine *engine.Engine
}

type Plugin struct {
	ID          string                                             `json:"id"`
	Title       string                                             `json:"title"`
	Permission  string                                             `json:"permission"`
	Description string                                             `json:"description"`
	Open        func(context.Context, Host, Request) (Page, error) `json:"-"`
	SetEnabled  func(Host, bool)                                   `json:"-"`
}

type Request struct {
	Op    string `json:"op"`
	Key   string `json:"key,omitempty"`
	Input string `json:"input,omitempty"`
}

type Page struct {
	Text       string      `json:"text"`
	Actions    []Action    `json:"actions"`
	Context    string      `json:"context,omitempty"`
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
}

// Checkpoint binds restored messages or draft context to its recorded model
// destination. It does not authorize a model request.
type Checkpoint struct {
	ID       string   `json:"id"`
	Account  string   `json:"account"`
	Model    string   `json:"model"`
	Binding  string   `json:"binding"`
	Messages []string `json:"messages,omitempty"`
	Fork     bool     `json:"fork,omitempty"`
}

type Action struct {
	Label   string `json:"label"`
	Op      string `json:"op"`
	Key     string `json:"key,omitempty"`
	Prompt  string `json:"prompt,omitempty"`
	Confirm string `json:"confirm,omitempty"`
}
