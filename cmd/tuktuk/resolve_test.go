package main

import (
	"encoding/json/v2"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"

	"tuktuk/internal/engine"
	"tuktuk/internal/home"
)

func TestResolveCLI(t *testing.T) {
	var writes atomic.Int32
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writes.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer receiver.Close()
	root, err := home.Open(t.TempDir() + "/state")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	if err := home.Dir(root, "workflows"); err != nil {
		t.Fatal(err)
	}
	const workflow = `{"version":1,"id":"notify","start":"split","steps":[{"id":"split","type":"parallel","children":["send","other"],"join":"allSettled","next":"end"},{"id":"send","type":"effect","action":"notify","body":{"case":42},"next":"sent"},{"id":"sent","type":"end"},{"id":"other","type":"end"},{"id":"end","type":"end"}]}`
	if err := home.Atomic(root, "workflows/notify.json", []byte(workflow)); err != nil {
		t.Fatal(err)
	}
	config := fmt.Sprintf(`{"notify":{"url":%q,"strategy":"manual"}}`, receiver.URL+"/notify")
	if err := home.Atomic(root, "effects.json", []byte(config)); err != nil {
		t.Fatal(err)
	}
	c := startCLI(t, root)
	view := func(method, path, request string) engine.View {
		t.Helper()
		data, err := c.call(method, path, []byte(request))
		if err != nil {
			t.Fatal(err)
		}
		var v engine.View
		if err := json.Unmarshal(data, &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	v := view("POST", "runs", `{"planId":"notify","commandId":"start","input":{}}`)
	if v.Status != "pending" || len(v.Tasks) != 3 || v.Tasks[1].ID != "c-send" || v.Tasks[1].Effect == nil {
		t.Fatalf("expected unresolved child effect: %+v", v)
	}
	task := v.Tasks[1]
	invoke := func(taskID, seq, resolution string) error {
		return clientCommand(root, []string{"resolve", v.ID, taskID, seq, resolution})
	}
	seq := strconv.Itoa(task.IntentSeq)
	if err := invoke(task.ID, "0", "notApplied"); err == nil || err.Error() != usage {
		t.Fatalf("invalid intent sequence: %v", err)
	}
	if err := invoke(task.ID, seq, "approve"); err == nil || err.Error() != usage {
		t.Fatalf("invalid resolution: %v", err)
	}
	if err := invoke(task.ID, seq, "notApplied"); err != nil {
		t.Fatal(err)
	}
	if got := view("GET", "runs/"+v.ID, ""); got.Status != "completed" || got.Tasks[1].State != "failed" || got.Tasks[1].Effect != nil {
		t.Fatalf("wrong result for child resolution: %+v", got)
	}
	if err := invoke(task.ID, seq, "applied"); err == nil || err.Error() != "409 Conflict" {
		t.Fatalf("stale resolution: %v", err)
	}
	if got := writes.Load(); got != 1 {
		t.Fatalf("resolve performed external writes; receiver saw %d total", got)
	}
}
