package server

import (
	"encoding/json/v2"
	"net/http/httptest"
	"strings"
	"testing"

	"tuktuk/internal/engine"
)

func TestChatPinsOneModelWithoutDispatch(t *testing.T) {
	root := contractHome(t)
	var runID string
	for i := range 2 {
		t.Run([]string{"new", "replay"}[i], func(t *testing.T) {
			h, _ := contractHandler(t, root, "operator-code")
			post := func(prompt string, status int) engine.View {
				cmd := engine.ChatRequest{CommandID: "first", Account: "lab", Model: "demo", Prompt: prompt}
				body, err := json.Marshal(cmd)
				if err != nil {
					t.Fatal(err)
				}
				r := httptest.NewRequest("POST", "/api/v1/chat?summary=1", strings.NewReader(string(body)))
				r.Header.Set("Authorization", "Bearer operator-code")
				w := contractResponse(t, h, r, status)
				var v engine.View
				if status == 200 && json.Unmarshal(w.Body.Bytes(), &v) != nil {
					t.Fatal("invalid preview")
				}
				return v
			}
			const prompt = `["hello","hi","again"]`
			v := post(prompt, 200)
			if len(v.Tasks) != 1 || v.Tasks[0].Phase != "model" || v.Tasks[0].Model.Prompt != prompt || v.Tasks[0].Model.Warning != "" || i > 0 && v.ID != runID {
				t.Fatalf("unexpected preview: %+v", v)
			}
			runID = v.ID
			post(`["changed"]`, 409)
			post(`["hello","hi"]`, 400)
		})
	}
}
