package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"tuktuk/internal/deployment"
	"tuktuk/internal/home"
	"tuktuk/internal/server"
	"tuktuk/internal/tui"
)

func main() {
	if len(os.Args) == 2 && os.Args[1] == "version" {
		fmt.Println("tuktuk 0.1.0")
		return
	}
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) == 0 && !tui.Interactive() {
		return errors.New(usage)
	}
	path := os.Getenv("TUKTUK_HOME")
	if path == "" {
		dir, err := os.UserHomeDir()
		if err != nil {
			return err
		}
		path = filepath.Join(dir, ".tuktuk")
	}
	root, err := home.Open(path)
	if err != nil {
		return err
	}
	defer root.Close()
	if len(args) == 0 {
		return launch(root)
	}
	addModels := len(args) > 1 && args[0] == "models" && args[1] == "add"
	if addModels || args[0] == "storage" || (args[0] == "plugin" && len(args) > 1 &&
		(args[1] == "grant-transform" || args[1] == "revoke-transform")) {
		lock, err := root.Open(".")
		if err != nil {
			return err
		}
		defer lock.Close()
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			return fmt.Errorf("cannot acquire the offline maintenance lock: %w", err)
		}
		if addModels {
			return addModelAccount(root, args[2:])
		}
		if args[0] == "storage" {
			return storageCommand(root, args[1:])
		}
		return transformCommand(root, args[1:])
	}
	if len(args) > 0 && args[0] == "audit" {
		return auditCommand(root, args[1:])
	}
	if len(args) == 1 && args[0] == "serve" {
		ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer cancel()
		return server.Serve(ctx, root)
	}
	return clientCommand(root, args)
}

func launch(root *os.Root) error {
	profile, err := deployment.Current()
	if err != nil {
		return err
	}
	open := func() error { return clientCommand(root, []string{"tui"}) }
	// Never substitute a shell process for an isolated system service.
	if profile == deployment.Restricted || profile == deployment.AirGapped {
		return open()
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	ready := make(chan struct{})
	done := make(chan error, 1)
	go func() { done <- server.ServeSession(ctx, root, ready) }()
	select {
	case err := <-done:
		if errors.Is(err, server.ErrHomeLocked) {
			return open()
		}
		return err
	case <-ready:
		err := open()
		stop()
		return errors.Join(err, <-done)
	}
}
