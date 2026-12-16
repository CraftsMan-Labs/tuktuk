// Command tuktuk-release signs, verifies, and installs offline TukTuk releases.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

const usage = `usage:
  tuktuk-release keygen SEED_FILE
  tuktuk-release sign SEED_FILE ARTIFACT
  tuktuk-release verify PINNED_PUBLIC_KEY APPROVED_SHA256 ARTIFACT SIGNATURE
  tuktuk-release install PINNED_PUBLIC_KEY APPROVED_SHA256 ARTIFACT SIGNATURE DESTINATION`

const maxArtifactSize = 256 << 20

var errArtifactTooLarge = fmt.Errorf("artifact exceeds the %d MiB limit", maxArtifactSize>>20)

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(args []string, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "keygen":
		if len(args) == 2 {
			return keygen(args[1], stdout)
		}
	case "sign":
		if len(args) == 3 {
			seed := make([]byte, ed25519.SeedSize)
			if err := readHex(args[1], seed); err != nil {
				return err
			}
			f, err := openArtifact(args[2])
			if err != nil {
				return err
			}
			defer f.Close()
			digest, err := hashArtifact(f, nil)
			if err != nil {
				return err
			}
			sig := ed25519.Sign(ed25519.NewKeyFromSeed(seed), signatureMessage(digest))
			_, err = fmt.Fprintf(stdout, "%x\n", sig)
			return err
		}
	case "verify", "install":
		if args[0] == "verify" && len(args) == 5 || args[0] == "install" && len(args) == 6 {
			approved, err := authenticateApproval(args[1], args[2], args[4])
			if err != nil {
				return err
			}
			f, err := openArtifact(args[3])
			if err != nil {
				return err
			}
			defer f.Close()
			if args[0] == "install" {
				return install(f, args[5], approved)
			}
			return matchArtifact(f, nil, approved)
		}
	}
	return errors.New(usage)
}

func keygen(path string, stdout io.Writer) error {
	pub, key, err := ed25519.GenerateKey(nil)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, writeErr := fmt.Fprintf(f, "%x\n", key.Seed())
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return errors.Join(err, os.Remove(path))
	}
	_, err = fmt.Fprintf(stdout, "%x\n", pub)
	return err
}

func signatureMessage(digest [sha256.Size]byte) []byte {
	return append([]byte("tuktuk-release-v1\x00sha256\x00"), digest[:]...)
}

func authenticateApproval(publicKey, approvedDigest, signaturePath string) ([sha256.Size]byte, error) {
	var approved [sha256.Size]byte
	if err := decodeHex(approved[:], []byte(approvedDigest)); err != nil {
		return approved, fmt.Errorf("approved SHA-256: %w", err)
	}
	pub := make(ed25519.PublicKey, ed25519.PublicKeySize)
	if err := decodeHex(pub, []byte(publicKey)); err != nil {
		return approved, fmt.Errorf("pinned Ed25519 public key: %w", err)
	}
	var sig [ed25519.SignatureSize]byte
	if err := readHex(signaturePath, sig[:]); err != nil {
		return approved, fmt.Errorf("release signature: %w", err)
	}
	if !ed25519.Verify(pub, signatureMessage(approved), sig[:]) {
		return approved, errors.New("signature does not match the pinned public key and approved SHA-256")
	}
	return approved, nil
}

func decodeHex(dst, src []byte) error {
	if len(src) == hex.EncodedLen(len(dst)) {
		if _, err := hex.Decode(dst, src); err == nil {
			return nil
		}
	}
	return fmt.Errorf("expected %d hexadecimal digits", hex.EncodedLen(len(dst)))
}

func readHex(path string, dst []byte) error {
	f, _, err := openRegular(path)
	if err != nil {
		return err
	}
	defer f.Close()
	// Leave room for a trailing newline and one byte to detect overlong input.
	src, err := io.ReadAll(io.LimitReader(f, int64(hex.EncodedLen(len(dst))+2)))
	if err != nil {
		return err
	}
	return decodeHex(dst, bytes.TrimSuffix(src, []byte{'\n'}))
}

func openRegular(path string) (*os.File, int64, error) {
	// Do not follow a transferred symlink or block on a named pipe.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err == nil && info.Mode().IsRegular() {
		return f, info.Size(), nil
	}
	f.Close()
	if err != nil {
		return nil, 0, err
	}
	return nil, 0, fmt.Errorf("%q is not a regular file", path)
}

func openArtifact(path string) (*os.File, error) {
	f, size, err := openRegular(path)
	if err != nil {
		return nil, err
	}
	if size > maxArtifactSize {
		f.Close()
		return nil, errArtifactTooLarge
	}
	return f, nil
}

func hashArtifact(source io.Reader, stage io.Writer) ([sha256.Size]byte, error) {
	var digest [sha256.Size]byte
	h := sha256.New()
	var dest io.Writer = h
	if stage != nil {
		dest = io.MultiWriter(h, stage)
	}
	// Also bound the copy if a file grows after the size check.
	n, err := io.Copy(dest, io.LimitReader(source, maxArtifactSize+1))
	if err != nil {
		return digest, err
	}
	if n > maxArtifactSize {
		return digest, errArtifactTooLarge
	}
	h.Sum(digest[:0])
	return digest, nil
}

func matchArtifact(source io.Reader, stage io.Writer, approved [sha256.Size]byte) error {
	actual, err := hashArtifact(source, stage)
	if err != nil {
		return err
	}
	if actual != approved {
		return errors.New("artifact SHA-256 does not match the approved digest")
	}
	return nil
}

func install(source io.Reader, destination string, approved [sha256.Size]byte) error {
	f, err := os.CreateTemp(filepath.Dir(destination), ".tuktuk-release-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	// Hash the same stream that is staged; never reopen the source after checking it.
	if err := matchArtifact(source, f, approved); err != nil {
		return err
	}
	if err := f.Chmod(0o755); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), destination)
}
