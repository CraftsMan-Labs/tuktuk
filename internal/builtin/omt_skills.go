package builtin

var skillsModule = instructionsModule{
	title:         "Skills",
	catalogFile:   "omt-skills-catalog.json",
	stateFile:     "omt-skills-state.json",
	example:       `{"version":1,"packages":{"go-style":{"source":"team-handbook","versions":[{"version":"v1","kind":"skill","scope":"demo","match":"src/*.go","text":"Use descriptive names."}]}}}`,
	help:          `A skill has kind "skill" and contains instructions only. Search by package or source ID. In Preview draft context, select an active skill and enter its project and optional target. A skill never executes a command or attaches itself automatically.`,
	previewPrompt: "Active skill ID, project ID (or global), and optional relative target; e.g. go-style demo src/main.go",
	skills:        true,
}

var skillsPlugin = Plugin{
	ID:          "omt-skills",
	Title:       "Skills",
	Permission:  "omt:declarative-skills",
	Description: "Discover, pin and activate private declarative skills and explicitly prepare matching skill text for a draft.",
	Open:        skillsModule.open,
}
