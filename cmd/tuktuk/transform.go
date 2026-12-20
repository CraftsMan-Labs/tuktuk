package main

import (
	"errors"
	"os"

	"tuktuk/internal/deployment"
	"tuktuk/internal/extensions"
	"tuktuk/internal/plan"
)

func transformCommand(root *os.Root, args []string) error {
	if len(args) != 2 || (args[0] != "grant-transform" && args[0] != "revoke-transform") || !plan.ValidID(args[1]) {
		return errors.New("usage: tuktuk plugin grant-transform <id> | tuktuk plugin revoke-transform <id>")
	}
	profile, err := deployment.Current()
	if err != nil {
		return err
	}
	if profile == deployment.Restricted || profile == deployment.AirGapped {
		return errors.New("extensions disabled by deployment profile")
	}
	if args[0] == "grant-transform" {
		return extensions.GrantTransform(root, args[1])
	}
	return extensions.RevokeTransform(root, args[1])
}
