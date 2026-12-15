package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"

	"tuktuk/internal/home"
)

func Serve(ctx context.Context, root *os.Root) error {
	// Lock the home directory inode itself. No stale PID files or replaceable lock file.
	lock, err := root.Open(".")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return fmt.Errorf("cannot lock TukTuk home (already serving?): %w", err)
	}
	for _, name := range []string{"address", "secret"} {
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		defer root.Remove(name)
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	host := listener.Addr().String()
	secret := home.Token(32)
	ctx, cancel := context.WithCancel(ctx)
	var timersDone chan struct{}
	defer func() {
		cancel()
		if timersDone != nil {
			<-timersDone
		}
	}()
	handler, e, err := newHandler(ctx, root, host, secret)
	if err != nil {
		return err
	}
	if err = home.Atomic(root, "secret", []byte(secret)); err != nil {
		return err
	}
	if err = home.Atomic(root, "address", []byte(host)); err != nil {
		return err
	}
	timersDone = make(chan struct{})
	go func() {
		defer close(timersDone)
		e.RunTimers(ctx)
	}()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 15 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 16 << 10,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	done := make(chan struct{})
	context.AfterFunc(ctx, func() { defer close(done); srv.Shutdown(context.Background()) })
	fmt.Printf("Listening on http://%s — run tuktuk web for the login code\n", host)
	err = srv.Serve(listener)
	// Drain HTTP-owned work even if Serve failed before the caller cancelled.
	// The deferred timer join also keeps its in-flight work inside the home lock.
	cancel()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
