package builtin

var rulesModule = instructionsModule{
	title:         "Prompt rules and hooks",
	catalogFile:   "omt-rules-catalog.json",
	stateFile:     "omt-rules-state.json",
	example:       `{"version":1,"packages":{"go-rule":{"source":"team-handbook","versions":[{"version":"v1","kind":"rule","scope":"demo","slot":"style","match":"src/*.go","text":"Use descriptive names."}]},"review-hook":{"source":"team-handbook","versions":[{"version":"v1","kind":"hook","scope":"global","hook":"append","text":"Check scope before proposing a change."}]}}}`,
	help:          `A rule has kind "rule", a slot ID and optional priority (-100 to 100). Project rules beat global rules in the same slot, then higher priority wins. A tie blocks preparation. Winning slots are listed in alphabetical order. A hook has kind "hook" and hook "prepend" or "append"; it contributes literal text only during explicit draft preview, with project hooks first, then higher priority, then package ID. No hooks run on model streams or have access to tools, files, or the network.`,
	previewPrompt: "Project ID (or global) and optional relative target; e.g. demo src/main.go",
}

var rulesPlugin = Plugin{
	ID:          "omt-rules",
	Title:       "Prompt rules and hooks",
	Permission:  "omt:declarative-rules",
	Description: "Manage private scoped prompt rules and literal draft hooks; resolve precedence and explicitly prepare the result.",
	Open:        rulesModule.open,
}
