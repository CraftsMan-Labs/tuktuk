package builtin

import (
	"context"
	"encoding/base64"
	"errors"
	"strings"
)

var evalPlugin = Plugin{
	ID: "omt-eval", Title: "Isolated eval", Permission: "isolated-eval-v1",
	Description: "Evaluate explicitly reviewed Python and JavaScript cells in persistent, offline rootless Podman interpreters. In-memory state is discarded when the sandbox stops.",
	Open: func(ctx context.Context, host Host, req Request) (Page, error) {
		return openOMTRuntime(ctx, host, req, omtEval)
	},
	SetEnabled: func(host Host, enabled bool) { setOMTRuntimeEnabled(host.Root, omtEval, enabled) },
}

// One base64-encoded UTF-8 cell per line; source never becomes a host argument
// and neither interpreter uses an interactive TTY. Their global namespaces belong
// to the container process and survive between cells.
const omtRuntimePython = `import base64, sys, traceback

def run():
    namespace = {"__name__": "__main__"}
    for line in sys.stdin.buffer:
        try:
            source = base64.b64decode(line.rstrip(b"\n"), validate=True).decode("utf-8")
            try:
                expression = compile(source, "<cell>", "eval")
            except SyntaxError:
                exec(compile(source, "<cell>", "exec"), namespace)
            else:
                result = eval(expression, namespace)
                if result is not None:
                    print(repr(result))
        except Exception:
            traceback.print_exc()

run()
`

const omtRuntimeJavaScript = `(async () => {
  const vm = require('node:vm');
  const readline = require('node:readline');
  const inspect = require('node:util').inspect;
  globalThis.require = require;
  for await (const line of readline.createInterface({input: process.stdin, crlfDelay: Infinity})) {
    try {
      const source = Buffer.from(line, 'base64').toString('utf8');
      const result = await vm.runInThisContext(source, {filename: '<cell>'});
      if (result !== undefined) console.log(inspect(result));
    } catch (error) {
      console.error(error);
    }
  }
})();`

func omtRuntimeEvalArgs(kind string) []string {
	switch kind {
	case "python":
		return []string{"python3", "-I", "-u", "-c", omtRuntimePython}
	case "javascript":
		return []string{"node", "--max-old-space-size=96", "-e", omtRuntimeJavaScript}
	default:
		return nil
	}
}

func omtRuntimeEvalCell(input string) (string, error) {
	if len(input) > 4096 || strings.TrimSpace(input) == "" {
		return "", errors.New("enter a nonempty cell of at most 4096 bytes")
	}
	return base64.StdEncoding.EncodeToString([]byte(input)) + "\n", nil
}
