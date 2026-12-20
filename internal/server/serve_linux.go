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

var ErrHomeLocked = errors.New("cannot lock TukTuk home (already serving?)")

func Serve(ctx context.Context, root *os.Root) error {
	return ServeSession(ctx, root, nil)
}

// ServeSession closes ready after publishing the endpoint for an embedded
// client. A standalone server announces the address on stdout instead.
func ServeSession(ctx context.Context, root *os.Root, ready chan<- struct{}) error {
	// Lock the home directory inode itself. No stale PID files or replaceable lock file.
	lock, err := root.Open(".")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return fmt.Errorf("%w: %w", ErrHomeLocked, err)
		}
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
	defer cancel()
	handler, e, err := newHandler(ctx, root, host, secret)
	if err != nil {
		if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return err
	}
	var timersDone chan struct{}
	defer func() {
		cancel()
		e.Stop()
		if timersDone != nil {
			<-timersDone
		}
		e.Wait()
		if handler.watchDone != nil {
			<-handler.watchDone
		}
	}()
	if ctx.Err() != nil {
		return nil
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
	context.AfterFunc(ctx, func() {
		defer close(done)
		e.Stop()
		srv.Shutdown(context.Background())
	})
	if ready == nil {
		fmt.Printf("Listening on http://%s — run tuktuk web for the login code\n", host)
	} else {
		close(ready)
	}
	err = srv.Serve(listener)
	// Stop engine admission and drain accepted HTTP handlers even if Serve
	// failed before the caller cancelled. The deferred joins keep all other
	// service-owned work inside the home lock.
	cancel()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
