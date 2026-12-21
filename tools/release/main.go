// Command release tells existing copies about a new version, by signing it.
//
//	go run ./tools/release key          make the signing key, once
//	go run ./tools/release sign 1.2.0   sign a release that is on GitHub
//
// The key stays on the developer's PC. Whoever has it can put programs on every
// computer that runs the app, and without it no more updates can be sent, so
// keep a copy somewhere safe and offline.
package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"bunshare/internal/core"
	"bunshare/internal/update"
)

const repo = "https://github.com/KrantuZiru/burrow"

func main() {
	err := errors.New("say key, or sign and a version")
	switch a := os.Args[1:]; {
	case len(a) == 1 && a[0] == "key":
		err = makeKey()
	case len(a) == 2 && a[0] == "sign":
		err = sign(a[1])
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func keyPath() (string, error) {
	if p := os.Getenv("BUNSHARE_KEY"); p != "" {
		return p, nil
	}
	home, err := os.UserHomeDir()
	return filepath.Join(home, "bunshare-signing-key", "update.key"), err
}

func makeKey() error {
	p, err := keyPath()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return err
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600) // never replaces one
	if err != nil {
		return err
	}
	_, err = f.WriteString(base64.StdEncoding.EncodeToString(key.Seed()) + "\n")
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	fmt.Println("the private key is in", p)
	fmt.Println("public key, for internal/update/update.go:", base64.StdEncoding.EncodeToString(pub))
	return nil
}

func loadKey() (ed25519.PrivateKey, error) {
	p, err := keyPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(p)
	if err != nil {
		return nil, err
	}
	seed, err := base64.StdEncoding.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(seed) != ed25519.SeedSize {
		return nil, errors.New("the signing key is damaged")
	}
	return ed25519.NewKeyFromSeed(seed), nil
}

func git(args ...string) (string, error) {
	b, err := exec.Command("git", args...).Output()
	return strings.TrimSpace(string(b)), err
}

func sign(version string) error {
	if version != core.Version {
		return fmt.Errorf("this is the code of %s, not %s", core.Version, version)
	}
	// The release must have been built from the tag that was made on this PC.
	tag := "refs/tags/v" + version
	mine, err := git("rev-parse", tag)
	if err != nil {
		return fmt.Errorf("there is no tag v%s here", version)
	}
	theirs, err := git("ls-remote", repo, tag)
	if err != nil || !strings.HasPrefix(theirs, mine) {
		return fmt.Errorf("the tag on GitHub isn't the one on this PC: %s, %s", theirs, mine)
	}
	key, err := loadKey()
	if err != nil {
		return err
	}
	list, err := fetch(version, "SHA256SUMS.txt")
	if err != nil {
		return err
	}
	r := update.Release{Version: version, Files: map[string]update.File{}}
	for system, name := range map[string]string{"windows/amd64": "bunshare.exe", "linux/amd64": "bunshare-linux.tar.gz"} {
		b, err := fetch(version, name)
		if err != nil {
			return err
		}
		h := sha256.Sum256(b)
		sum := hex.EncodeToString(h[:])
		if !bytes.Contains(list, []byte(sum)) {
			return fmt.Errorf("%s doesn't match its published checksum", name)
		}
		r.Files[system] = update.File{Name: name, Size: int64(len(b)), SHA256: sum}
		fmt.Println(name, len(b), sum)
	}
	sealed, err := update.Seal(key, r)
	if err != nil {
		return err
	}
	if _, err := update.Open(sealed); err != nil {
		return fmt.Errorf("the app wouldn't accept this key: %w", err)
	}
	if err := os.WriteFile("update.signed", sealed, 0o644); err != nil {
		return err
	}
	fmt.Println("wrote update.signed. Existing copies see it once it is pushed to main")
	return nil
}

func fetch(version, name string) ([]byte, error) {
	resp, err := http.Get(repo + "/releases/download/v" + version + "/" + name)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", name, resp.Status)
	}
	return io.ReadAll(resp.Body)
}
