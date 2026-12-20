package tui

import (
	"bufio"
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"tuktuk/internal/engine"
	"tuktuk/internal/model"
)

func (s api) streamChat(ctx context.Context, q query, out chan<- update) {
	v, err := s.chatResponse(ctx, q, out)
	if err == nil && (v.ID != q.id || v.PlanID != "chat" || len(v.Tasks) != 1 || v.Tasks[0].ID != v.ID || v.LastSeq < 1) {
		err = errors.New("invalid chat result")
	}
	select {
	case out <- update{view: v, err: err}:
	case <-ctx.Done():
	}
}

func (s api) chatResponse(ctx context.Context, q query, out chan<- update) (*engine.View, error) {
	res, err := s.open(ctx, q.command.path+"?summary=1&stream=1", q.command.body, false)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d %s", res.StatusCode, http.StatusText(res.StatusCode))
	}
	reader := &io.LimitedReader{R: res.Body, N: 16 << 20}
	media, _, _ := strings.Cut(res.Header.Get("Content-Type"), ";")
	if media != "application/x-ndjson" {
		var v engine.View
		if json.UnmarshalRead(reader, &v) != nil || reader.N == 0 {
			return nil, errors.New("invalid model reply")
		}
		return &v, nil
	}
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(nil, 2<<20)
	var text strings.Builder
	var next time.Time
	for scanner.Scan() {
		var item struct {
			Delta string       `json:"delta"`
			View  *engine.View `json:"view"`
			Error string       `json:"error"`
		}
		if json.Unmarshal(scanner.Bytes(), &item) != nil || item.Error != "" || reader.N == 0 {
			break
		}
		if item.View != nil && item.Delta == "" {
			return item.View, nil
		}
		if item.View != nil || item.Delta == "" || text.Len()+len(item.Delta) > model.MaxOutputBytes {
			break
		}
		text.WriteString(item.Delta)
		// The next frame supersedes any skipped intermediate preview. A slow
		// terminal must not stall the provider or lose the committed result.
		if now := time.Now(); !now.Before(next) {
			select {
			case out <- update{partial: text.String()}:
				next = now.Add(16 * time.Millisecond)
			case <-ctx.Done():
				return nil, ctx.Err()
			default:
			}
		}
	}
	return nil, errors.New("reply stream interrupted")
}
