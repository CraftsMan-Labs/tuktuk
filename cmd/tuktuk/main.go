package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"tuktuk/internal/home"
	"tuktuk/internal/server"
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
