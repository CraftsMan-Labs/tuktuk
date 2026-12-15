package plan

import (
	"strings"
	"testing"
)

func TestEffectContract(t *testing.T) {
	const doc = `{"version":1,"id":"sample","start":"send","steps":[{"id":"send","type":"effect","action":"notify","body":{},"next":"done"},{"id":"done","type":"end"}]}`
	limit := `{"x":"` + strings.Repeat("x", MaxInput-8) + `"}`
	for _, body := range []string{`{}`, limit, `{ "z": 9007199254740993, "a":1.20 }`} {
		p, err := Parse([]byte(strings.Replace(doc, `{}`, body, 1)))
		if err != nil {
			t.Fatal(err)
		}
		if body[1] == ' ' && string(p.Steps["send"].Body) != `{"a":1.20,"z":9007199254740993}` {
			t.Fatal("dispatch body changed number tokens")
		}
	}
	for _, edit := range [][2]string{
		{`{}`, `null`}, {`{}`, `[]`}, {`{}`, `{"a":1,"a":2}`}, {`{}`, `{ ` + limit[1:]},
		{`"body":{},`, ``}, {`"notify"`, `"../notify"`}, {`"done"`, `"send"`}, {`"done"`, `"missing"`},
		{`"action"`, `"url"`}, {`"body"`, `"strategy":"manual","body"`}, {`"body"`, `"key":null,"body"`},
	} {
		if _, err := Parse([]byte(strings.Replace(doc, edit[0], edit[1], 1))); err == nil {
			t.Errorf("accepted replacement of %s (%d bytes)", edit[0], len(edit[1]))
		}
	}
}
