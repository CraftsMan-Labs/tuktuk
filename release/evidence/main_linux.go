// Command evidence records static evidence for the two Linux service profiles.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"syscall"
)

const (
	usage           = "usage: evidence APPROVED_SHA256 EXECUTABLE RESTRICTED_UNIT AIR_GAPPED_UNIT"
	maxArtifactSize = 256 << 20 // Same transfer ceiling as tuktuk-release.
	maxUnitSize     = 16 << 10

	// Exact bytes intentionally reject even syntax-preserving edits. Update pins only
	// after unit review; checking a candidate against a sibling file is not a pin.
	restrictedSHA256 = "37596ce4c2d11b1246b865e959c5b25efaa8d0620c4afc59e2a66f472a8988a5"
	airGappedSHA256  = "9f0911a0c40db6a1cc05673c4f6da2ad53f0b4a5e8feaa4c7b1e421b77f8ac27"
)

type report struct {
	Format     string   `json:"format"`
	Scope      string   `json:"scope"`
	Authorized bool     `json:"authorized"`
	Artifact   artifact `json:"artifact"`
	Units      [2]unit  `json:"units"`
}

type artifact struct {
	SHA256 string `json:"sha256"`
	Bytes  int64  `json:"bytes"`
}

type unit struct {
	Name   string   `json:"name"`
	SHA256 string   `json:"sha256"`
	Lines  []string `json:"lines"`
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, out io.Writer) error {
	if len(args) != 4 {
		return errors.New(usage)
	}
	pin := args[0]
	if len(pin) != hex.EncodedLen(sha256.Size) || strings.Trim(pin, "0123456789abcdef") != "" {
		return errors.New("approved SHA-256 must be 64 lowercase hexadecimal digits")
	}
	r := report{Format: "tuktuk-static-evidence-v1", Scope: "artifact digest and base units only; no signature, build, or host checks"}
	var err error
	r.Units[0], err = checkUnit(args[2], "tuktuk-restricted.service", restrictedSHA256)
	if err != nil {
		return fmt.Errorf("restricted unit: %w", err)
	}
	r.Units[1], err = checkUnit(args[3], "tuktuk-air-gapped.service", airGappedSHA256)
	if err != nil {
		return fmt.Errorf("air-gapped unit: %w", err)
	}
	r.Artifact, err = checkArtifactDigest(args[1], pin)
	if err != nil {
		return fmt.Errorf("candidate executable: %w", err)
	}

	enc := json.NewEncoder(out)
	enc.SetIndent("", "  ")
	return enc.Encode(r)
}

func checkUnit(path, name, pin string) (unit, error) {
	f, err := openRegular(path, maxUnitSize)
	if err != nil {
		return unit{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxUnitSize+1))
	if err != nil {
		return unit{}, err
	}
	if len(data) > maxUnitSize {
		return unit{}, errors.New("unit exceeds size limit")
	}
	actual := fmt.Sprintf("%x", sha256.Sum256(data))
	if actual != pin {
		return unit{}, fmt.Errorf("unit SHA-256 %s does not match reviewed SHA-256 %s", actual, pin)
	}
	// Keep directive order and repetitions without interpreting systemd syntax.
	return unit{Name: name, SHA256: actual, Lines: strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")}, nil
}

func checkArtifactDigest(path, pin string) (artifact, error) {
	f, err := openRegular(path, maxArtifactSize)
	if err != nil {
		return artifact{}, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, io.LimitReader(f, maxArtifactSize+1))
	if err != nil {
		return artifact{}, err
	}
	if n == 0 || n > maxArtifactSize {
		return artifact{}, errors.New("artifact must be nonempty and at most 256 MiB")
	}
	actual := hex.EncodeToString(h.Sum(nil))
	if actual != pin {
		return artifact{}, errors.New("artifact SHA-256 does not match the approved digest")
	}
	return artifact{SHA256: actual, Bytes: n}, nil
}

func openRegular(path string, maxSize int64) (*os.File, error) {
	// Refuse symlink leaves and never block opening a transferred named pipe.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !info.Mode().IsRegular() {
		err = fmt.Errorf("%q is not a regular file", path)
	}
	if err == nil && info.Size() > maxSize {
		err = fmt.Errorf("%q exceeds the %d-byte limit", path, maxSize)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
