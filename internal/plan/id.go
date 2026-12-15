package plan

import "regexp"

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func ValidID(id string) bool { return identifier.MatchString(id) }
