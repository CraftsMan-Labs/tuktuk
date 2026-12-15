package plan

import (
	"strings"
	"testing"
)

func TestSignalValidation(t *testing.T) {
	const wait = `{"id":"first","type":"signal","signal":"done","key":"case","onSignal":"second","until":"2020-01-01T00:00:00.123456789Z","onTimeout":"end"}`
	const doc = `{"version":1,"id":"case","start":"first","steps":[` + wait + `,{"id":"second","type":"signal","signal":"done","key":"next","onSignal":"end"},{"id":"end","type":"end"}]}`
	p, err := Parse([]byte(doc))
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.SignalFrom("second", "done", "case"); ok {
		t.Fatal("past wait reachable")
	}
	if s, ok := p.SignalFrom("first", "done", "next"); !ok || s.ID != "second" {
		t.Fatal("future wait missing")
	}
	for _, tc := range [][2]string{
		{`"next"`, `"case"`}, {`"next"`, `"bad/key"`}, {`"signal":"done"`, `"signal":null`},
		{`,"onTimeout":"end"`, ``}, {`"onTimeout":"end"`, `"onTimeout":"first"`}, {`"onTimeout":"end"`, `"onTimeout":"missing"`},
		{`"onSignal":"end"`, `"onSignal":"end","until":null`}, {`"onSignal":"end"`, `"onSignal":"end","onTimeout":"end"`},
		{`123456789Z`, `1234567890Z`}, {`123456789Z`, `123+00:00`}, {`123456789Z`, `123`}, {`"type":"end"`, `"type":"end","key":null`},
	} {
		if _, err := Parse([]byte(strings.Replace(doc, tc[0], tc[1], 1))); err == nil {
			t.Errorf("accepted %q", tc)
		}
	}
}
