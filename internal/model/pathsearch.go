package model

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"

	"tuktuk/internal/deployment"
	"tuktuk/internal/pathsearch"
)

const (
	findPathTool    = "find_path"
	maxFindArgs     = 2048
	findDescription = `"name":"` + findPathTool + `","description":"Only for a user request to locate one file or folder on their machine: propose a search by its literal base name. The operator must approve and choose the scope; you will not see the results. Do not guess a name or path."`
	findSchema      = `{"type":"object","properties":{"kind":{"type":"string","enum":["file","folder","any"]},"name":{"type":"string","description":"One literal base name, not a path or glob pattern"}},"required":["kind","name"],"additionalProperties":false}`
)

// Offer the optional tool only when the latest chat turn asks to find a
// local item. Text-only endpoints may reject tools; never retry a billed POST.
var searchIntent = regexp.MustCompile(`(?i)\b(find|fund|locate|look(?:ing)? for|where (?:is|are|did|can|would)|search for|track down)\b`)
var searchTarget = regexp.MustCompile(`(?i)\b(files?|folders?|directories|directory|dirs?|paths?|filesystem|(?:on|in) (?:my|this|the|our) (?:machine|computer|laptop|desktop|disk))\b`)

func (p accountPolicy) allowsPathSearch() bool {
	return p.deployment == deployment.Legacy || p.deployment == deployment.Connected
}

func searchTools(mode, prompt string) jsontext.Value {
	if !searchIntent.MatchString(prompt) || !searchTarget.MatchString(prompt) {
		return nil
	}
	switch mode {
	case "custom":
		return jsontext.Value(`[{"type":"function","function":{` + findDescription + `,"parameters":` + findSchema + `}}]`)
	case "anthropic":
		return jsontext.Value(`[{` + findDescription + `,"input_schema":` + findSchema + `}]`)
	default:
		return jsontext.Value(`[{"type":"function",` + findDescription + `,"parameters":` + findSchema + `}]`)
	}
}

// Convert one completed tool call to a reviewable chat action. The provider
// never executes anything, sees results or gets to supply a search root.
func searchProposal(name string, args []byte) (string, error) {
	var q pathsearch.Query
	if name != findPathTool || len(args) > maxFindArgs || json.Unmarshal(args, &q, json.RejectUnknownMembers(true)) != nil || !q.Valid() {
		return "", ErrUncertain
	}
	return q.Command(), nil
}
