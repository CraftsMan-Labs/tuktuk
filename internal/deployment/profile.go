// Package deployment reads the operator's process-wide policy ceiling.
package deployment

import (
	"errors"
	"os"
)

type Profile string

const (
	Legacy     Profile = "legacy"
	Connected  Profile = "connected"
	Restricted Profile = "restricted"
	AirGapped  Profile = "air-gapped"
)

// Current reads TUKTUK_PROFILE. Only an empty setting selects legacy behavior.
func Current() (Profile, error) {
	p := Profile(os.Getenv("TUKTUK_PROFILE"))
	switch p {
	case "":
		return Legacy, nil
	case Connected, Restricted, AirGapped:
		return p, nil
	default:
		return "", errors.New("invalid TUKTUK_PROFILE: expected connected, restricted, air-gapped, or empty")
	}
}
