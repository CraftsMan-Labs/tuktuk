package pathsearch

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"
)

const (
	SharedPrefix          = "Shared file excerpt:\n"
	SharedTruncatedSuffix = "\n[Excerpt truncated]\n"
	maxSourceBytes        = 256 << 10
)

// FindFiles lists private search results and returns the shareable exact file
// matches shown in those results. It never returns their contents.
func FindFiles(ctx context.Context, root string, q Query) (text string, complete bool, files []string) {
	scope := sharingScope{state: absolute(os.Getenv("TUKTUK_HOME"))}
	text, complete = find(ctx, root, q, &scope, func(path string) {
		if _, err := scope.read(ctx, path, nil); err == nil {
			files = append(files, path)
		}
	})
	return text, complete, files
}

// Candidate identifies an eligible result at the time of review.
type Candidate struct {
	Path    string
	scope   sharingScope
	version fileVersion
}

// FindFilesExcept also excludes the server's explicit state root from review.
func FindFilesExcept(ctx context.Context, root string, q Query, excludedRoot string) (text string, complete bool, files []Candidate) {
	scope := sharingScope{state: absolute(os.Getenv("TUKTUK_HOME")), excluded: absolute(excludedRoot)}
	text, complete = find(ctx, root, q, &scope, func(path string) {
		var version fileVersion
		if _, err := scope.read(ctx, path, &version); err == nil {
			files = append(files, Candidate{Path: path, scope: scope, version: version})
		}
	})
	return text, complete, files
}

// ReadCandidate rejects a file changed or replaced since its selection review.
func ReadCandidate(ctx context.Context, candidate Candidate) (string, error) {
	candidate.scope.state = absolute(os.Getenv("TUKTUK_HOME"))
	var version fileVersion
	data, err := candidate.scope.read(ctx, candidate.Path, &version)
	if err != nil || !sameFile(&candidate.version.stat, &version.stat) || candidate.version.sum != version.sum {
		return "", errShareFile
	}
	return excerpt(data), nil
}

// ReadShared revalidates a selected absolute path and returns only the bounded
// excerpt, without a filename or path added to the source text.
func ReadShared(ctx context.Context, path string) (string, error) {
	scope := sharingScope{state: absolute(os.Getenv("TUKTUK_HOME"))}
	data, err := scope.read(ctx, path, nil)
	if err != nil {
		return "", err
	}
	return excerpt(data), nil
}

func excerpt(data []byte) string {
	limit := maxText - len(SharedPrefix)
	if len(data) <= limit {
		return SharedPrefix + string(data)
	}
	limit -= len(SharedTruncatedSuffix)
	for !utf8.RuneStart(data[limit]) {
		limit--
	}
	// Prefer ending on a complete line if one ends near the byte limit.
	const lineWindow = 256
	if newline := bytes.LastIndexByte(data[limit-lineWindow:limit], '\n'); newline >= 0 {
		limit = limit - lineWindow + newline + 1
	}
	return SharedPrefix + string(data[:limit]) + SharedTruncatedSuffix
}

// ValidShared validates a stored sharing result, not its authorization.
func ValidShared(result string) bool {
	body, ok := strings.CutPrefix(result, SharedPrefix)
	return ok && len(body) > 0 && len(result) <= maxText && utf8.ValidString(body) && strings.IndexFunc(body, unsafeText) < 0
}

func unsafeText(r rune) bool {
	return r != '\n' && r != '\t' && !unicode.IsPrint(r)
}

var errShareFile = errors.New("The selected file is no longer available for sharing or is not eligible.")

type sharingScope struct {
	state, excluded string
}

func absolute(path string) string {
	if path == "" {
		return ""
	}
	abs, _ := filepath.Abs(path)
	return abs
}

func under(path, root string) bool {
	if root == "" {
		return false
	}
	rest, ok := strings.CutPrefix(path, root)
	return ok && (root == "/" || rest == "" || rest[0] == '/')
}

func (s sharingScope) deniedPrefix(path string) bool {
	if under(path, s.state) || under(path, s.excluded) {
		return true
	}
	first, rest, _ := strings.Cut(path[1:], "/")
	switch first {
	case "proc", "sys", "dev", "run", "etc", "boot":
		return true
	case "var":
		sub, _, _ := strings.Cut(rest, "/")
		switch sub {
		case "cache", "lib", "log", "run", "spool":
			return true
		}
	}
	return false
}

func (s sharingScope) deniedPath(path string) bool {
	if s.deniedPrefix(path) {
		return true
	}
	if path != "/" {
		for part := range strings.SplitSeq(path[1:], "/") {
			if deniedComponent(part) {
				return true
			}
		}
	}
	return false
}

func deniedComponent(name string) bool {
	if name == "" || name[0] == '.' || strings.TrimSpace(name) != name || !utf8.ValidString(name) || strings.IndexFunc(name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return true
	}
	lower := strings.ToLower(name)
	stem, _, _ := strings.Cut(lower, ".")
	switch stem {
	case "id_rsa", "id_dsa", "id_ecdsa", "id_ed25519", "authorized_keys", "known_hosts", "kubeconfig", "netrc", "htpasswd", "passwd", "shadow", "keyring", "keystore", "private", "private_key", "private-key", "api_key", "api-key", "apikey", "access_key", "access-key", "env", "dotenv", "npmrc", "pypirc", "dockercfg", "pgpass":
		return true
	}
	for word := range strings.FieldsFuncSeq(lower, func(r rune) bool { return r == '_' || r == '-' || r == '.' || r == ' ' }) {
		switch word {
		case "secret", "secrets", "credential", "credentials", "password", "passwords", "token", "tokens":
			return true
		}
	}
	return false
}

func sourceName(name string) bool {
	name = strings.ToLower(name)
	switch name {
	case "changelog", "dockerfile", "gemfile", "license", "makefile", "notice", "readme", "rakefile":
		return true
	}
	switch filepath.Ext(name) {
	case ".awk", ".bash", ".c", ".cc", ".clj", ".cmake", ".conf", ".cpp", ".cs", ".css", ".csv", ".cxx", ".dart", ".elm", ".erl", ".ex", ".exs", ".fish", ".go", ".h", ".hpp", ".hs", ".html", ".ini", ".java", ".jl", ".js", ".json", ".jsonl", ".jsx", ".kt", ".kts", ".lua", ".m", ".md", ".mdx", ".mjs", ".ml", ".nix", ".php", ".pl", ".proto", ".py", ".pyi", ".r", ".rb", ".rs", ".rst", ".scala", ".sh", ".sql", ".svelte", ".swift", ".tex", ".tf", ".toml", ".ts", ".tsx", ".txt", ".vue", ".xml", ".yaml", ".yml", ".zig", ".zsh":
		return true
	}
	return false
}

type fileVersion struct {
	stat syscall.Stat_t
	sum  [sha256.Size]byte
}

func sameFile(a, b *syscall.Stat_t) bool {
	return a.Dev == b.Dev && a.Ino == b.Ino && a.Mode == b.Mode && a.Nlink == b.Nlink && a.Size == b.Size && a.Ctim == b.Ctim && a.Mtim == b.Mtim
}

func (s sharingScope) read(ctx context.Context, path string, capture *fileVersion) ([]byte, error) {
	if !filepath.IsAbs(path) || path != filepath.Clean(path) || s.deniedPath(path) || !sourceName(filepath.Base(path)) {
		return nil, errShareFile
	}
	dir, err := openRoot(ctx, filepath.Dir(path))
	if err != nil {
		return nil, errShareFile
	}
	defer dir.Close()

	pin, err := syscall.Openat(int(dir.Fd()), filepath.Base(path), oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, errShareFile
	}
	defer syscall.Close(pin)
	var stat syscall.Stat_t
	if syscall.Fstat(pin, &stat) != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFREG || stat.Nlink != 1 || stat.Size <= 0 || stat.Size > maxSourceBytes || !ordinaryFS(pin) || ctx.Err() != nil {
		return nil, errShareFile
	}

	// Reopen the pinned inode, never the name. A replacement symlink, FIFO
	// or device cannot be opened between the regular-file check and the read.
	file, err := os.Open("/proc/self/fd/" + strconv.Itoa(pin))
	if err != nil {
		return nil, errShareFile
	}
	defer file.Close()
	// One extra byte detects growth without extending the read limit.
	data := make([]byte, int(stat.Size)+1)
	n, err := io.ReadFull(file, data)
	if err != io.ErrUnexpectedEOF || n != int(stat.Size) || ctx.Err() != nil {
		return nil, errShareFile
	}
	var after syscall.Stat_t
	if syscall.Fstat(int(file.Fd()), &after) != nil || !sameFile(&stat, &after) {
		return nil, errShareFile
	}
	raw := data[:n]
	data = raw
	if bytes.IndexByte(raw, '\r') >= 0 {
		data = bytes.ReplaceAll(raw, []byte("\r\n"), []byte("\n"))
	}
	if !utf8.Valid(data) || bytes.IndexFunc(data, unsafeText) >= 0 || ctx.Err() != nil {
		return nil, errShareFile
	}
	if capture != nil {
		*capture = fileVersion{stat: stat, sum: sha256.Sum256(raw)}
	}
	return data, nil
}

// Protect against pseudo-filesystems mounted outside their usual roots.
func ordinaryFS(fd int) bool {
	var stat syscall.Statfs_t
	if syscall.Fstatfs(fd, &stat) != nil {
		return false
	}
	switch uint32(stat.Type) {
	case 0x9fa0, 0x62656572, 0x1cd1, 0x27e0eb, 0x63677270, 0x74726163, 0x64626720, 0x62656570, 0x73636673, 0xcafe4a11:
		// proc, sysfs, devpts, cgroup (v1/v2), tracefs, debugfs, configfs, securityfs, bpf.
		return false
	}
	return true
}
