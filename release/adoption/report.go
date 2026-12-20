package main

import (
	"regexp"
	"slices"
	"strings"
)

const (
	issueTitle      = "TukTuk installation report"
	reportHeader    = "TukTuk adoption v1"
	installedPrefix = "Installed: "
	enabledPrefix   = "Enabled: "
	emptyList       = "-"
)

var pluginID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

type report struct {
	installed []string
	enabled   []string
}

func (r report) body() string {
	return reportHeader + "\n" + installedPrefix + formatList(r.installed) + "\n" + enabledPrefix + formatList(r.enabled)
}

func formatList(ids []string) string {
	if len(ids) == 0 {
		return emptyList
	}
	return strings.Join(ids, ",")
}

func parseReport(body string) (report, bool) {
	body = strings.TrimSuffix(strings.ReplaceAll(body, "\r\n", "\n"), "\n")
	lines := strings.SplitN(body, "\n", 4)
	if len(lines) != 3 || lines[0] != reportHeader {
		return report{}, false
	}
	installed, ok := parseList(lines[1], installedPrefix)
	if !ok {
		return report{}, false
	}
	enabled, ok := parseList(lines[2], enabledPrefix)
	if !ok {
		return report{}, false
	}
	for _, id := range enabled {
		if _, found := slices.BinarySearch(installed, id); !found {
			return report{}, false
		}
	}
	return report{installed: installed, enabled: enabled}, true
}

func parseList(line, prefix string) ([]string, bool) {
	value, ok := strings.CutPrefix(line, prefix)
	if !ok {
		return nil, false
	}
	if value == emptyList {
		return nil, true
	}
	ids := strings.Split(value, ",")
	for i, id := range ids {
		if id == emptyList || !pluginID.MatchString(id) || (i > 0 && id <= ids[i-1]) {
			return nil, false
		}
	}
	return ids, true
}
