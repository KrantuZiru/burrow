//go:build !store

// Package update finds, checks and installs new versions. The Microsoft Store
// version is built without it, because Windows updates that one.
//
// The list of the newest release is a file in the repository, signed with a key
// that is only on the developer's PC. Whoever takes over the GitHub account can
// hide an update, but can't make the app run something else.
package update

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"

	"bunshare/internal/core"
)

// Variables, so that tests can use their own.
var (
	publicKey = "1NiFvbPu2kl/nxnBFyvJUCirrPshX3x5Utu0U45k8jo="
	repo      = "https://github.com/KrantuZiru/burrow"
	current   = core.Version
)

const (
	signedAs = "bunshare update v1\n" // a signature made for anything else doesn't count
	maxFile  = 300 << 20
)

// File is one platform's download.
type File struct {
	Name   string `json:"name"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

type Release struct {
	Version string          `json:"version"`
	Files   map[string]File `json:"files"` // by GOOS/GOARCH
}

var errNotGenuine = errors.New("the update isn't signed by Bunshare's developer, so it was refused")

var errChanged = errors.New("the download isn't the file Bunshare's developer signed, so it was refused")

// Seal signs a release: one line with the signature, then what was signed.
func Seal(key ed25519.PrivateKey, r Release) ([]byte, error) {
	b, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	sig := ed25519.Sign(key, append([]byte(signedAs), b...))
	return append([]byte(base64.StdEncoding.EncodeToString(sig)+"\n"), b...), nil
}

// Open is the opposite of Seal, and refuses anything not signed with the key.
func Open(sealed []byte) (*Release, error) {
	line, b, _ := bytes.Cut(sealed, []byte("\n"))
	sig, err := base64.StdEncoding.DecodeString(string(line))
	key, kerr := base64.StdEncoding.DecodeString(publicKey)
	if err != nil || kerr != nil || len(key) != ed25519.PublicKeySize || !ed25519.Verify(key, append([]byte(signedAs), b...), sig) {
		return nil, errNotGenuine
	}
	var r Release
	if err := json.Unmarshal(b, &r); err != nil {
		return nil, err
	}
	if _, ok := parse(r.Version); !ok {
		return nil, errors.New("the update has no proper version number")
	}
	return &r, nil
}

var versionForm = regexp.MustCompile(`^\d{1,5}\.\d{1,5}\.\d{1,5}$`)

func parse(v string) (n [3]int, ok bool) {
	if !versionForm.MatchString(v) {
		return n, false
	}
	for i, s := range strings.Split(v, ".") {
		n[i], _ = strconv.Atoi(s)
	}
	return n, true
}

func newer(a, b string) bool {
	x, ok1 := parse(a)
	y, ok2 := parse(b)
	for i := range x {
		if x[i] != y[i] {
			return ok1 && ok2 && x[i] > y[i]
		}
	}
	return false
}

// secure allows plain http only to this computer, for tests.
func secure(u *url.URL) error {
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "https" || (u.Scheme == "http" && ip != nil && ip.IsLoopback()) {
		return nil
	}
	return errors.New("the update server isn't secure")
}

var client = &http.Client{CheckRedirect: func(r *http.Request, via []*http.Request) error {
	if len(via) > 5 {
		return errors.New("too many redirects")
	}
	return secure(r.URL)
}}

func get(ctx context.Context, address string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, err
	}
	if err := secure(req.URL); err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Bunshare") // nothing about this copy or device
	resp, err := client.Do(req)
	if err != nil {
		return nil, errors.New("GitHub can't be reached")
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("GitHub answered with error %d", resp.StatusCode)
	}
	return resp, nil
}

// Check returns the newest release, or nil if this is it.
func Check(ctx context.Context) (*Release, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	resp, err := get(ctx, repo+"/raw/main/update.signed")
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return nil, errors.New("the connection to GitHub was lost")
	}
	r, err := Open(b)
	if err != nil || !newer(r.Version, current) {
		return nil, err
	}
	return r, nil
}

// Page is where a person can download the release.
func (r *Release) Page() string { return repo + "/releases/tag/v" + r.Version }

// CanInstall reports whether the app can replace itself here. On a Mac that
// could bring back the warnings for apps that aren't signed by Apple.
func (r *Release) CanInstall() bool {
	_, ok := r.Files[runtime.GOOS+"/"+runtime.GOARCH]
	return ok && (runtime.GOOS == "windows" || runtime.GOOS == "linux")
}

// beside names a file next to the program: bunshare.exe -> bunshare.old.exe
func beside(exe, what string) string {
	ext := filepath.Ext(exe)
	if !strings.EqualFold(ext, ".exe") {
		ext = ""
	}
	return exe[:len(exe)-len(ext)] + "." + what + ext
}

// Install downloads the release, checks it, and puts it in place of exe. The
// program that is running keeps running. If anything goes wrong, exe is still
// the old version.
func (r *Release) Install(ctx context.Context, exe string, progress func(part float64)) error {
	f, ok := r.Files[runtime.GOOS+"/"+runtime.GOARCH]
	if !ok || f.Size <= 0 || f.Size > maxFile || f.Name != filepath.Base(f.Name) {
		return errors.New("there is no update for this system")
	}
	fresh := beside(exe, "new")
	os.Remove(fresh)
	out, err := os.OpenFile(fresh, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o755)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return fmt.Errorf("Bunshare isn't allowed to change files in %s. Move it to a folder of your own, such as one in Documents, and start it from there", filepath.Dir(exe))
		}
		return fmt.Errorf("can't write to the folder Bunshare is in: %w", err)
	}
	defer os.Remove(fresh) // it has moved by then if all went well
	defer out.Close()
	if err := r.download(ctx, f, out, progress); err != nil {
		return err
	}
	if strings.HasSuffix(f.Name, ".tar.gz") {
		if err := unpack(out); err != nil {
			return err
		}
	}
	if err := errors.Join(out.Sync(), out.Close()); err != nil {
		return err
	}
	// It has to run on this computer before the old one goes.
	tctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	said, err := exec.CommandContext(tctx, fresh, "--version").Output()
	if got := strings.TrimSpace(string(said)); err != nil || got != r.Version {
		return fmt.Errorf("the new version doesn't start here (%q, %v), so nothing was changed", got, err)
	}
	old := beside(exe, "old")
	os.Remove(old)
	if err := rename(exe, old); err != nil { // allowed while it is running
		return err
	}
	if err := rename(fresh, exe); err != nil {
		return errors.Join(err, rename(old, exe))
	}
	return nil
}

func (r *Release) download(ctx context.Context, f File, out io.Writer, progress func(float64)) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	stall := time.AfterFunc(time.Minute, cancel)
	defer stall.Stop()
	resp, err := get(ctx, repo+"/releases/download/v"+r.Version+"/"+url.PathEscape(f.Name))
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	h := sha256.New()
	buf, done := make([]byte, 256<<10), int64(0)
	for {
		n, err := resp.Body.Read(buf)
		stall.Reset(time.Minute)
		if done += int64(n); done > f.Size {
			return errChanged
		}
		h.Write(buf[:n])
		if _, werr := out.Write(buf[:n]); werr != nil {
			return werr
		}
		if progress != nil {
			progress(float64(done) / float64(f.Size))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return errors.New("the download was interrupted. Try again")
		}
	}
	if done != f.Size || hex.EncodeToString(h.Sum(nil)) != f.SHA256 {
		return errChanged
	}
	return nil
}

// unpack replaces a .tar.gz with the program inside it.
func unpack(f *os.File) error {
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	z, err := gzip.NewReader(f)
	if err != nil {
		return err
	}
	t := tar.NewReader(z)
	h, err := t.Next()
	if err != nil {
		return err
	}
	if h.Typeflag != tar.TypeReg || h.Name != "bunshare" || h.Size > maxFile {
		return errors.New("the update isn't packed as expected")
	}
	b, err := io.ReadAll(t)
	if err != nil {
		return err
	}
	if err := f.Truncate(0); err != nil {
		return err
	}
	_, err = f.WriteAt(b, 0)
	return err
}

// rename tries for a while, because virus scanners hold on to new files.
func rename(from, to string) (err error) {
	for range 20 {
		if err = os.Rename(from, to); err == nil {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return err
}

// UpdatedFlag tells the new version to wait for the old one to quit.
const UpdatedFlag = "--updated"

// Restart starts the program that is now at exe, with the same settings.
// The caller has to quit.
func Restart(exe string) error {
	args := []string{UpdatedFlag}
	for _, a := range os.Args[1:] {
		if s := strings.TrimLeft(a, "-"); s != "hidden" && s != "updated" {
			args = append(args, a)
		}
	}
	return exec.Command(exe, args...).Start()
}

// CleanUp removes the previous version, once the new one has proved itself.
func CleanUp(exe string) { os.Remove(beside(exe, "old")) }
