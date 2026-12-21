//go:build !store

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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// site plays GitHub, with a signing key of its own.
type site struct {
	key   ed25519.PrivateKey
	files map[string][]byte
	url   string
}

func newSite(t *testing.T) *site {
	pub, key, _ := ed25519.GenerateKey(nil)
	s := &site{key: key, files: map[string][]byte{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, ok := s.files[r.URL.Path]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if to, ok := strings.CutPrefix(string(b), "redirect "); ok {
			http.Redirect(w, r, to, http.StatusFound)
			return
		}
		w.Write(b)
	}))
	t.Cleanup(srv.Close)
	k, u, c := publicKey, repo, current
	t.Cleanup(func() { publicKey, repo, current = k, u, c })
	publicKey, repo, current, s.url = base64.StdEncoding.EncodeToString(pub), srv.URL, "1.2.0", srv.URL
	return s
}

func (s *site) publish(t *testing.T, version, name string, b []byte) *Release {
	h := sha256.Sum256(b)
	r := Release{version, map[string]File{runtime.GOOS + "/" + runtime.GOARCH: {name, int64(len(b)), hex.EncodeToString(h[:])}}}
	sealed, err := Seal(s.key, r)
	if err != nil {
		t.Fatal(err)
	}
	s.files["/raw/main/update.signed"] = sealed
	s.files["/releases/download/v"+version+"/"+name] = b
	return &r
}

func TestTheRealKeyIsUsable(t *testing.T) {
	if b, err := base64.StdEncoding.DecodeString(publicKey); err != nil || len(b) != ed25519.PublicKeySize {
		t.Fatal(b, err)
	}
	if !strings.HasPrefix(repo, "https://github.com/") {
		t.Fatal(repo)
	}
	// If there is a signed release in the repository, this app must accept it.
	if b, err := os.ReadFile("../../update.signed"); err == nil {
		if _, err := Open(b); err != nil {
			t.Fatal(err)
		}
	}
}

func TestOnlySignedAndNewer(t *testing.T) {
	s := newSite(t)
	check := func() (*Release, error) { return Check(context.Background()) }
	for v, want := range map[string]bool{"1.2.1": true, "1.10.0": true, "2.0.0": true, "1.2.0": false, "1.1.9": false, "0.9.9": false} {
		s.publish(t, v, "f", []byte("x"))
		if r, err := check(); err != nil || (r != nil) != want {
			t.Error(v, r, err)
		}
	}
	for _, v := range []string{"", "2", "2.0", "2.0.0-x", "../2.0.0", "99999999.0.0", "-1.0.0"} {
		s.publish(t, v, "f", []byte("x"))
		if r, err := check(); r != nil || err == nil {
			t.Errorf("accepted version %q", v)
		}
	}
	s.publish(t, "1.3.0", "f", []byte("x"))
	good := s.files["/raw/main/update.signed"]
	for i := range good { // any change at all
		bad := bytes.Clone(good)
		bad[i] ^= 1
		if _, err := Open(bad); err == nil {
			t.Fatalf("accepted a change at byte %d", i)
		}
	}
	for _, bad := range [][]byte{nil, []byte("\n"), good[:len(good)-1], append(bytes.Clone(good), ' '), []byte("<html>")} {
		if _, err := Open(bad); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
	_, other, _ := ed25519.GenerateKey(nil) // someone who took over the GitHub account
	forged, _ := Seal(other, Release{Version: "9.9.9"})
	s.files["/raw/main/update.signed"] = forged
	if r, err := check(); r != nil || err == nil {
		t.Error("accepted someone else's signature")
	}
	for _, to := range []string{"http://example.com/x", "ftp://example.com/x"} {
		s.files["/raw/main/update.signed"] = []byte("redirect " + to)
		if _, err := check(); err == nil {
			t.Error("followed a redirect to", to)
		}
	}
	delete(s.files, "/raw/main/update.signed")
	if _, err := check(); err == nil {
		t.Error("a missing list should be an error")
	}
}

// program builds a small program that says it is the given version, and with
// "stay" keeps running.
func program(t *testing.T, version string) []byte {
	dir := t.TempDir()
	src := `package main
import ("fmt"; "os"; "time")
func main() { if len(os.Args) > 1 && os.Args[1] == "stay" { fmt.Println("up"); time.Sleep(time.Minute) }; fmt.Println("` + version + `") }`
	os.WriteFile(filepath.Join(dir, "main.go"), []byte(src), 0o644)
	out := filepath.Join(dir, "p.exe")
	if b, err := exec.Command("go", "build", "-o", out, filepath.Join(dir, "main.go")).CombinedOutput(); err != nil {
		t.Fatal(err, string(b))
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestInstall(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("Macs only get a link")
	}
	s := newSite(t)
	v1, v2 := program(t, "1.2.0"), program(t, "1.3.0")
	dir := t.TempDir()
	exe := filepath.Join(dir, "my bunshare.exe")
	os.WriteFile(exe, v1, 0o755)
	says := func() string { b, _ := exec.Command(exe, "--version").Output(); return strings.TrimSpace(string(b)) }

	try := func(what string, r *Release) {
		t.Helper()
		if err := r.Install(context.Background(), exe, nil); err == nil {
			t.Errorf("%s: installed", what)
		} else {
			t.Logf("%s: %v", what, err)
		}
		if now, _ := os.ReadFile(exe); !bytes.Equal(now, v1) {
			t.Fatalf("%s: the old version is damaged", what)
		}
		if l, _ := os.ReadDir(dir); len(l) != 1 {
			t.Fatalf("%s: left files behind: %v", what, l)
		}
	}
	const path = "/releases/download/v1.3.0/bunshare.exe"
	r := s.publish(t, "1.3.0", "bunshare.exe", v2)
	changed := bytes.Clone(v2)
	changed[len(changed)/2] ^= 1
	s.files[path] = changed
	try("one bit changed", r)
	s.files[path] = v2[:len(v2)-1]
	try("cut short", r)
	s.files[path] = append(bytes.Clone(v2), 0)
	try("too long", r)
	s.files[path] = v1
	try("another genuine version", r)
	delete(s.files, path)
	try("missing", r)
	try("doesn't run", s.publish(t, "1.3.0", "bunshare.exe", []byte("not a program")))
	try("says it is another version", s.publish(t, "1.4.0", "bunshare.exe", v2))
	try("nothing for this system", &Release{Version: "1.3.0"})
	bad := s.publish(t, "1.3.0", "bunshare.exe", v2)
	for k, f := range bad.Files {
		f.Name = "../bunshare.exe"
		bad.Files[k] = f
	}
	try("a path as the name", bad)

	// While the old version is running.
	running := exec.Command(exe, "stay")
	out, _ := running.StdoutPipe()
	if err := running.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { running.Process.Kill(); running.Wait() }()
	out.Read(make([]byte, 2))
	r = s.publish(t, "1.3.0", "bunshare.exe", v2)
	part := 0.0
	if err := r.Install(context.Background(), exe, func(p float64) { part = p }); err != nil {
		t.Fatal(err)
	}
	if says() != "1.3.0" || part != 1 {
		t.Fatal(says(), part)
	}
	running.Process.Kill()
	running.Wait()
	for range 50 {
		if CleanUp(exe); len(must(os.ReadDir(dir))) == 1 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if l := must(os.ReadDir(dir)); len(l) != 1 {
		t.Error("the previous version is still there:", l)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestUnpack(t *testing.T) {
	pack := func(name string, kind byte) *os.File {
		var b bytes.Buffer
		z := gzip.NewWriter(&b)
		w := tar.NewWriter(z)
		h := &tar.Header{Name: name, Typeflag: kind, Mode: 0o755}
		if kind == tar.TypeReg {
			h.Size = 7
		} else {
			h.Linkname = "/etc/passwd"
		}
		w.WriteHeader(h)
		if kind == tar.TypeReg {
			w.Write([]byte("program"))
		}
		w.Close()
		z.Close()
		f := must(os.Create(filepath.Join(t.TempDir(), "f")))
		t.Cleanup(func() { f.Close() })
		f.Write(b.Bytes())
		return f
	}
	f := pack("bunshare", tar.TypeReg)
	if err := unpack(f); err != nil {
		t.Fatal(err)
	}
	if b := must(os.ReadFile(f.Name())); string(b) != "program" {
		t.Fatalf("%q", b)
	}
	if unpack(pack("../bunshare", tar.TypeReg)) == nil || unpack(pack("bunshare", tar.TypeSymlink)) == nil {
		t.Error("unpacked something else")
	}
}
