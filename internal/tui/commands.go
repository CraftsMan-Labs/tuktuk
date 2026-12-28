package tui

import "strings"

type shortcut struct{ name, hint string }

// Keep matching prefixes together so typing in the composer only takes a
// subslice. Commands are local actions, never text sent to a model.
var shortcuts = []shortcut{
	{"/login", "Sign in with ChatGPT"},
	{"/logout", "Disconnect a ChatGPT account"},
	{"/model", "Choose a model or filter by name"},
	{"/provider", "Add an API provider"},
	{"/plugins", "Inspector cards and built-in tools"},
	{"/new", "Clear this conversation"},
	{"/resume", "Search completed conversations"},
	{"/runs", "Workflows and approvals"},
	{"/branch", "Continue from an earlier turn"},
	{"/find", "Find a folder or file by exact name"},
	{"/fork", "Edit and resend an earlier prompt"},
	{"/session", "Context, destination and chat tools"},
	{"/settings", "Change the model request limit"},
	{"/hotkeys", "Keyboard shortcuts"},
	{"/inspect", "Open the current run"},
	{"/activity", "Active tasks and approvals"},
	{"/tools", "Browse built-in plugins"},
	{"/omt", "Search the agent workspace"},
	{"/quit", "Exit TukTuk"},
}

func (c *conversation) commands() []shortcut {
	if !strings.HasPrefix(c.draft, "/") {
		return nil
	}
	first := -1
	for i, cmd := range shortcuts {
		if strings.HasPrefix(cmd.name, c.draft) {
			if first < 0 {
				first = i
			}
		} else if first >= 0 {
			return shortcuts[first:i]
		}
	}
	if first >= 0 {
		return shortcuts[first:]
	}
	return nil
}

func cycle(index, count int, name string) int {
	if name == "up" {
		return (index + count - 1) % count
	}
	return (index + 1) % count
}
