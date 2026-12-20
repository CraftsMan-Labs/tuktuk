package builtin

import (
	"encoding/base64"
	"strings"
	"testing"
)

func TestOMTRuntimeEvalMultilineCellPreservesSource(t *testing.T) {
	const source = "message = 'héllo'\nprint(message)\n"
	frame, err := omtRuntimeFormatInput("python", source)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(frame, "\n") || strings.Count(frame, "\n") != 1 {
		t.Fatalf("multiline source split a cell across protocol frames: %q", frame)
	}
	decoded, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(frame, "\n"))
	if err != nil || string(decoded) != source {
		t.Fatalf("interpreter would receive %q, %v", decoded, err)
	}
	for _, invalid := range []string{" \n\t", "print('\x00')", strings.Repeat("a", 4097)} {
		if _, err := omtRuntimeFormatInput("javascript", invalid); err == nil {
			t.Fatal("accepted invalid cell")
		}
	}
	if _, err := omtRuntimeFormatInput("shell", "echo first\necho second"); err == nil {
		t.Fatal("one terminal input action accepted multiple lines")
	}
}
