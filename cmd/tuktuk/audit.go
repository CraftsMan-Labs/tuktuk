package main

import (
	"encoding/json/v2"
	"errors"
	"io"
	"os"
	"syscall"

	"tuktuk/internal/audit"
)

func auditCommand(root *os.Root, args []string) error {
	if len(args) != 1 || (args[0] != "checkpoint" && args[0] != "verify") {
		return errors.New("usage: tuktuk audit checkpoint | tuktuk audit verify < checkpoint.json")
	}
	lock, err := root.Open(".")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		return errors.New("cannot lock home; stop the server before checking audit history")
	}
	var checkpoint audit.Checkpoint
	if args[0] == "verify" {
		data, err := io.ReadAll(io.LimitReader(os.Stdin, 1025))
		if err != nil || len(data) > 1024 || json.Unmarshal(data, &checkpoint, json.RejectUnknownMembers(true)) != nil || checkpoint.Seq == 0 {
			return errors.New("invalid audit checkpoint")
		}
		return audit.Verify(root, checkpoint)
	}
	checkpoint, err = audit.Head(root)
	if err != nil {
		return err
	}
	return json.MarshalWrite(os.Stdout, checkpoint)
}
