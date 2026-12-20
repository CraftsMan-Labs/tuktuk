package tui

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"tuktuk/internal/extensions"
	"tuktuk/internal/home"
	"tuktuk/internal/plan"
)

// The widget stream is independent of the current task watch. In particular,
// a reload must not replace a pending review or cancel a model request.
func (s api) watchWidgets(ctx context.Context) <-chan []extensions.Widget {
	out := make(chan []extensions.Widget)
	go func() {
		for ctx.Err() == nil && s.readWidgets(ctx, out) {
			select {
			case <-ctx.Done():
				return
			case out <- nil: // don't keep displaying cards across a loss of authority
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
		}
	}()
	return out
}

func (s api) readWidgets(ctx context.Context, out chan<- []extensions.Widget) bool {
	res, err := s.openPath(ctx, "ui/events", nil, true, "")
	if err != nil {
		return true
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return res.StatusCode >= 500
	}
	stream := bufio.NewScanner(res.Body)
	for stream.Scan() {
		if !bytes.Equal(stream.Bytes(), []byte("event: ui.updated")) {
			continue
		}
		var widgets []extensions.Widget
		if err := s.readUI(ctx, "ui/widgets", &widgets); err != nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case out <- widgets:
		}
	}
	return true
}

func (s api) readUI(ctx context.Context, path string, dest any) error {
	res, err := s.openPath(ctx, path, nil, false, "")
	if err != nil {
		return err
	}
	defer res.Body.Close()
	return pluginResponse(res, dest)
}

func pluginResponse(res *http.Response, dest any) error {
	switch res.StatusCode {
	case http.StatusOK:
		if dest == nil {
			return nil
		}
		reader := io.LimitedReader{R: res.Body, N: 16 << 20}
		if json.UnmarshalRead(&reader, dest) != nil || reader.N == 0 {
			return errors.New("Invalid plugin response")
		}
		return nil
	case 403:
		return errors.New("Plugins disabled by policy")
	case 400:
		return errors.New("Check ID, package and permissions")
	case 409:
		return errors.New("Card changed. Refresh and review again.")
	case 413:
		return errors.New("Archive exceeds 1 MiB")
	}
	return fmt.Errorf("Plugin request failed (HTTP %d)", res.StatusCode)
}

type pluginRequest struct {
	verb, id, revision, file string
	data                     []byte
}

func (s api) pluginAction(ctx context.Context, cmd *pluginRequest, u *update) error {
	if cmd.id != "" && !plan.ValidID(cmd.id) {
		return errors.New("Invalid card ID")
	}
	path := "plugins/" + cmd.id + "/" + cmd.verb
	payload := cmd.data
	switch cmd.verb {
	case "list":
		return s.readUI(ctx, "plugins/cards", &u.cards)
	case "preview":
		return s.readUI(ctx, path, &u.preview)
	case "archive":
		path = "plugins/preview"
	case "import":
		path = "plugins/import"
	case "enable", "disable", "remove":
		payload = []byte{}
	}
	res, err := s.openPath(ctx, path, payload, false, cmd.revision)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if cmd.verb == "archive" {
		return pluginResponse(res, &u.preview)
	}
	if cmd.verb != "export" {
		var result string
		if err := pluginResponse(res, &result); err != nil {
			return err
		}
		want := cmd.verb + "d"
		if cmd.verb == "import" {
			want = "imported " + cmd.id + " (inactive)"
		}
		if result != want {
			return errors.New("Unexpected plugin result")
		}
		return nil
	}
	if err := pluginResponse(res, nil); err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(res.Body, extensions.MaxArchive+1))
	if err != nil || len(data) > extensions.MaxArchive || res.Header.Get("Content-Type") != "application/zip" {
		return errors.New("Invalid export response")
	}
	if card, err := extensions.PreviewArchive(data); err != nil || card.ID != cmd.id {
		return errors.New("Unexpected export package")
	}
	dir, err := os.OpenRoot(filepath.Dir(cmd.file))
	if err != nil {
		return errors.New("Cannot open destination directory")
	}
	defer dir.Close()
	if home.Create(dir, filepath.Base(cmd.file), data) != nil {
		return errors.New("Cannot save. Use a new writable path.")
	}
	return nil
}

func readArchive(path string) ([]byte, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, errors.New("Cannot open archive")
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || !st.Mode().IsRegular() {
		return nil, errors.New("Select a regular .tuk file")
	}
	data, err := io.ReadAll(io.LimitReader(f, extensions.MaxArchive+1))
	if err != nil || len(data) == 0 || len(data) > extensions.MaxArchive {
		return nil, errors.New("Expected a nonempty .tuk up to 1 MiB")
	}
	return data, nil
}
