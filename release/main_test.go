package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVerifiedInstall(t *testing.T) {
	dir := t.TempDir()
	seed := filepath.Join(dir, "seed")
	pub := strings.TrimSpace(releaseOutput(t, "keygen", seed))
	info, err := os.Stat(seed)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("signing seed permissions = %o, want 600", info.Mode().Perm())
	}
	if err := run([]string{"keygen", seed}, io.Discard); err == nil {
		t.Fatal("key generation replaced an existing signing seed")
	}

	artifact := writeFixture(t, dir, "artifact", "reviewed TukTuk binary")
	sig := writeFixture(t, dir, "artifact.sig", releaseOutput(t, "sign", seed, artifact))
	approved := fmt.Sprintf("%x", sha256.Sum256([]byte("reviewed TukTuk binary")))
	destination := writeFixture(t, dir, "tuktuk", "previous version")
	releaseOutput(t, "verify", pub, approved, artifact, sig)
	releaseOutput(t, "install", pub, approved, artifact, sig, destination)
	if got, err := os.ReadFile(destination); err != nil || string(got) != "reviewed TukTuk binary" {
		t.Fatalf("installed content = %q, error = %v", got, err)
	}
	info, err = os.Stat(destination)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o755 {
		t.Fatalf("installed permissions = %o, want 755", info.Mode().Perm())
	}
}

func TestRejectsUnapprovedReleases(t *testing.T) {
	dir := t.TempDir()
	seedBytes := bytes.Repeat([]byte{7}, ed25519.SeedSize)
	seed := writeFixture(t, dir, "seed", fmt.Sprintf("%x\n", seedBytes))
	otherSeed := writeFixture(t, dir, "other-seed", fmt.Sprintf("%x\n", bytes.Repeat([]byte{8}, ed25519.SeedSize)))
	pub := fmt.Sprintf("%x", ed25519.NewKeyFromSeed(seedBytes).Public())
	approved := fmt.Sprintf("%x", sha256.Sum256([]byte("approved payload")))
	artifact := writeFixture(t, dir, "approved", "approved payload")
	altered := writeFixture(t, dir, "altered", "replaced payload")
	oversized := writeFixture(t, dir, "oversized", "")
	if err := os.Truncate(oversized, maxArtifactSize+1); err != nil {
		t.Fatal(err)
	}
	correctSignature := releaseOutput(t, "sign", seed, artifact)
	sig := writeFixture(t, dir, "approved.sig", correctSignature)
	otherSig := writeFixture(t, dir, "other-signer.sig", releaseOutput(t, "sign", otherSeed, artifact))
	unapprovedSig := writeFixture(t, dir, "unapproved.sig", releaseOutput(t, "sign", seed, altered))
	badSig := writeFixture(t, dir, "bad.sig", correctSignature+"extra data\n")

	for _, tc := range []struct {
		name, key, digest, artifact, sig, want string
	}{
		{"altered bytes", pub, approved, altered, sig, "artifact SHA-256"},
		{"unsigned", pub, approved, artifact, filepath.Join(dir, "absent.sig"), "release signature"},
		{"malformed signature", pub, approved, artifact, badSig, "hexadecimal digits"},
		{"untrusted signer", pub, approved, artifact, otherSig, "pinned public key"},
		{"signed but unapproved", pub, approved, altered, unapprovedSig, "approved SHA-256"},
		{"oversized sparse artifact", pub, approved, oversized, sig, "256 MiB limit"},
		{"approval required", pub, "", artifact, sig, "approved SHA-256"},
		{"key pin required", "", approved, artifact, sig, "pinned Ed25519 public key"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dest := writeFixture(t, t.TempDir(), "tuktuk", "current installation")
			for _, args := range [][]string{
				{"verify", tc.key, tc.digest, tc.artifact, tc.sig},
				{"install", tc.key, tc.digest, tc.artifact, tc.sig, dest},
			} {
				if err := run(args, io.Discard); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("%s error = %v, want %q", args[0], err, tc.want)
				}
			}
			if got, err := os.ReadFile(dest); err != nil || string(got) != "current installation" {
				t.Fatalf("failed install changed existing content to %q, error = %v", got, err)
			}
		})
	}
}

func releaseOutput(t *testing.T, args ...string) string {
	t.Helper()
	var stdout bytes.Buffer
	if err := run(args, &stdout); err != nil {
		t.Fatalf("%s: %v", args[0], err)
	}
	return stdout.String()
}

func writeFixture(t *testing.T, dir, name, content string) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}
