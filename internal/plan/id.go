package plan

import "regexp"

var identifier = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var modelName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,127}$`)

func ValidID(id string) bool { return identifier.MatchString(id) }

func ValidModelName(name string) bool { return len(name) <= 128 && modelName.MatchString(name) }
