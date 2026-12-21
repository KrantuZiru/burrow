package core

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// --- helpers ---

func freePort(t testing.TB) int {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func newNode(t testing.TB, name string) *Node {
	t.Helper()
	dir := t.TempDir()
	n, err := New(Options{DataDir: filepath.Join(dir, "data"), Name: name, Port: freePort(t), DownloadDir: filepath.Join(dir, "downloads"), Loopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(n.Stop)
	return n
}

func (n *Node) addrT() []string { return []string{fmt.Sprintf("127.0.0.1:%d", n.Port())} }

func pairNodes(t testing.TB, a, b *Node) {
	t.Helper()
	b.OnPairRequest = func(r *PairRequest) { r.Answer(true) }
	b.OpenPairing()
	o, err := a.StartPair(context.Background(), b.ID(), b.addrT())
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Confirm(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func shareDir(t testing.TB, owner *Node, peer *Node, level string) (id, dir string) {
	t.Helper()
	dir = filepath.Join(t.TempDir(), "shared")
	os.Mkdir(dir, 0o755)
	id, err := owner.AddShare(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.SetAccess(id, peer.ID(), level); err != nil {
		t.Fatal(err)
	}
	return id, dir
}

func write(t testing.TB, p string, b []byte) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitTransfers(t *testing.T, n *Node) []Transfer {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		busy := false
		for _, x := range n.Transfers() {
			busy = busy || x.State == Queued || x.State == Running
		}
		if !busy {
			return n.Transfers()
		}
	}
	t.Fatal("transfers never finished")
	return nil
}

// raw sends a request as node n, bypassing all client-side checks.
func raw(t *testing.T, n, to *Node, method, path string, q url.Values, body string) (int, string) {
	t.Helper()
	c := n.newClient(to.ID(), to.addrT)
	defer c.close()
	req, _ := http.NewRequest(method, "https://bunshare"+path+"?"+q.Encode(), strings.NewReader(body))
	resp, err := c.hc.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// --- pairing ---

func TestPairingShowsSameCodeAndStoresBoth(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	codes := make(chan string, 1)
	b.OnPairRequest = func(r *PairRequest) { codes <- r.Code; r.Answer(true) }
	b.OpenPairing()
	o, err := a.StartPair(context.Background(), "", b.addrT()) // by address only
	if err != nil {
		t.Fatal(err)
	}
	if got := <-codes; got != o.Code || len(got) != 7 {
		t.Fatalf("codes differ: %q and %q", got, o.Code)
	}
	if len(a.Config().Peers)+len(b.Config().Peers) != 0 {
		t.Fatal("stored before both users agreed")
	}
	if err := o.Confirm(context.Background()); err != nil {
		t.Fatal(err)
	}
	ac, bc := a.Config(), b.Config()
	if ac.Peer(b.ID()) == nil || bc.Peer(a.ID()) == nil {
		t.Fatal("not stored on both sides")
	}
	if b.PairingOpen() {
		t.Fatal("pairing should switch off after a success")
	}
}

func TestPairingNeedsBothSides(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	if _, err := a.StartPair(context.Background(), b.ID(), b.addrT()); err == nil {
		t.Fatal("paired while pairing was switched off")
	}
	b.OpenPairing()
	b.OnPairRequest = func(r *PairRequest) { r.Answer(false) }
	o, err := a.StartPair(context.Background(), b.ID(), b.addrT())
	if err != nil {
		t.Fatal(err)
	}
	if o.Confirm(context.Background()) == nil {
		t.Fatal("confirmed although B declined")
	}
	// B agrees, A doesn't.
	got := make(chan *PairRequest, 1)
	b.OnPairRequest = func(r *PairRequest) { r.Answer(true); got <- r }
	if o, err = a.StartPair(context.Background(), b.ID(), b.addrT()); err != nil {
		t.Fatal(err)
	}
	r := <-got
	o.Cancel()
	<-r.Done()
	if r.Paired() || len(a.Config().Peers)+len(b.Config().Peers) != 0 {
		t.Fatal("stored a pairing that only one side accepted")
	}
}

func TestPairingCannotBeSteered(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	b.OpenPairing()
	// Skipping ahead to confirm must fail.
	if c, _ := raw(t, a, b, "POST", "/pair/confirm", nil, "{}"); c == 200 {
		t.Fatal("confirmed without a code")
	}
	raw(t, a, b, "POST", "/pair/start", nil, `{"name":"x","port":1}`)
	if c, _ := raw(t, a, b, "POST", "/pair/confirm", nil, "{}"); c == 200 {
		t.Fatal("confirmed before the code was shown")
	}
	nonce := `{"nonce":"` + strings.Repeat("00", nonceSize) + `"}`
	if c, _ := raw(t, a, b, "POST", "/pair/nonce", nil, nonce); c != 200 {
		t.Fatal("first nonce refused")
	}
	if c, _ := raw(t, a, b, "POST", "/pair/nonce", nil, nonce); c == 200 {
		t.Fatal("a second nonce was accepted, so the code could be searched for")
	}
	raw(t, a, b, "POST", "/pair/cancel", nil, "{}")
	for i := 1; i < pairAttempts; i++ {
		raw(t, a, b, "POST", "/pair/start", nil, `{"name":"x","port":1}`)
		raw(t, a, b, "POST", "/pair/cancel", nil, "{}")
	}
	if c, _ := raw(t, a, b, "POST", "/pair/start", nil, `{"name":"x","port":1}`); c == 200 || b.PairingOpen() {
		t.Fatal("unlimited pairing attempts")
	}
}

// hostile is a fake device with a real key that answers however it likes.
func hostile(t *testing.T, h http.HandlerFunc) (id string, addr string) {
	t.Helper()
	ident, err := LoadIdentity(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := httptest.NewUnstartedServer(h)
	s.TLS = ident.serverTLS()
	s.Config.ErrorLog = nil
	s.StartTLS()
	t.Cleanup(s.Close)
	return ident.ID, s.Listener.Addr().String()
}

func TestPairingDetectsBrokenCommitment(t *testing.T) {
	a := newNode(t, "A")
	id, addr := hostile(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pair/start":
			writeJSON(w, pairStartReply{Name: "evil", Commit: strings.Repeat("ab", 32)})
		case "/pair/nonce":
			writeJSON(w, pairNonceMsg{Nonce: strings.Repeat("cd", nonceSize)})
		}
	})
	if _, err := a.StartPair(context.Background(), id, []string{addr}); err == nil {
		t.Fatal("accepted a nonce that doesn't match its commitment")
	}
}

// --- who gets in ---

func TestStrangersGetNothing(t *testing.T) {
	a, b, stranger := newNode(t, "A"), newNode(t, "B"), newNode(t, "S")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	write(t, filepath.Join(dir, "f.txt"), []byte("secret"))
	q := url.Values{"share": {id}, "path": {"f.txt"}, "name": {"x"}, "size": {"0"}, "mod": {"0"}}
	for _, r := range []string{"GET /v1/ping", "GET /v1/shares", "GET /v1/list", "GET /v1/file", "PUT /v1/file", "POST /v1/mkdir", "POST /v1/delete"} {
		m, p, _ := strings.Cut(r, " ")
		if c, body := raw(t, stranger, b, m, p, q, ""); c != 403 || strings.Contains(body, "secret") {
			t.Errorf("%s as a stranger: %d %s", r, c, body)
		}
	}
	// No key at all, and old TLS, must not even connect.
	for _, conf := range []*tls.Config{
		{InsecureSkipVerify: true},
		{InsecureSkipVerify: true, MaxVersion: tls.VersionTLS12, Certificates: []tls.Certificate{stranger.ident.cert}},
	} {
		c, err := tls.Dial("tcp", b.addrT()[0], conf)
		if err == nil {
			fmt.Fprintf(c, "GET /v1/ping HTTP/1.1\r\nHost: x\r\n\r\n")
			c.SetReadDeadline(time.Now().Add(5 * time.Second))
			if k, _ := c.Read(make([]byte, 100)); k > 0 {
				t.Error("got an answer without a valid key")
			}
			c.Close()
		}
	}
}

func TestImpostorIsRefused(t *testing.T) {
	a, b, evil := newNode(t, "A"), newNode(t, "B"), newNode(t, "B")
	pairNodes(t, a, b)
	c := a.newClient(b.ID(), evil.addrT) // B's address now leads to evil
	if err := c.call(context.Background(), "/v1/ping", nil, nil, nil); !errors.Is(err, ErrWrongDevice) {
		t.Fatalf("want ErrWrongDevice, got %v", err)
	}
	// With the real address also known, the fake one is only a detour.
	c = a.newClient(b.ID(), func() []string { return append(evil.addrT(), b.addrT()...) })
	if err := c.call(context.Background(), "/v1/ping", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestPermissions(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	ro, dir := shareDir(t, b, a, AccessRead)
	write(t, filepath.Join(dir, "f.txt"), []byte("x"))
	hidden, _ := shareDir(t, b, a, "")

	list, err := a.Shares(b.ID())
	if err != nil || len(list) != 1 || list[0].ID != ro || list[0].Write {
		t.Fatalf("shares: %v %v", list, err)
	}
	if _, err := a.List(context.Background(), b.ID(), hidden, ""); err == nil {
		t.Fatal("listed a share without access")
	}
	for _, r := range []string{"PUT /v1/file", "POST /v1/mkdir", "POST /v1/delete"} {
		m, p, _ := strings.Cut(r, " ")
		q := url.Values{"share": {ro}, "path": {""}, "name": {"new"}, "size": {"0"}, "mod": {"0"}}
		if c, _ := raw(t, a, b, m, p, q, ""); c != 403 {
			t.Errorf("%s on a read-only share: %d", r, c)
		}
	}
	b.SetPaused(true)
	if _, err := a.Shares(b.ID()); err == nil {
		t.Fatal("answered while paused")
	}
	b.SetPaused(false)
	if err := b.Unpair(a.ID()); err != nil {
		t.Fatal(err)
	}
	if _, err := a.Shares(b.ID()); err == nil {
		t.Fatal("still has access after unpairing")
	}
	pairNodes(t, a, b)
	if list, err := a.Shares(b.ID()); err != nil || len(list) != 0 {
		t.Fatalf("old access came back after pairing again: %v %v", list, err)
	}
}

func TestOwnSettingsCantBeShared(t *testing.T) {
	a := newNode(t, "A")
	for _, d := range []string{a.dir, filepath.Dir(a.dir), filepath.VolumeName(a.dir) + string(filepath.Separator)} {
		if _, err := a.AddShare(d); err == nil {
			t.Errorf("shared %s, which exposes the device key", d)
		}
	}
	sub := filepath.Join(a.dir, "sub")
	os.Mkdir(sub, 0o755)
	if _, err := a.AddShare(sub); err == nil {
		t.Error("shared a folder inside the settings folder")
	}
}

func TestOnlyLocalAddresses(t *testing.T) {
	for s, want := range map[string]bool{"192.168.1.5": true, "10.0.0.1": true, "172.16.3.3": true, "127.0.0.1": true,
		"169.254.1.1": true, "::ffff:192.168.1.5": true, "8.8.8.8": false, "172.32.0.1": false, "::ffff:8.8.8.8": false, "0.0.0.0": false} {
		if isLocal(netip.MustParseAddr(s)) != want {
			t.Errorf("isLocal(%s) should be %v", s, want)
		}
	}
}

// --- staying inside the folder ---

func link(t *testing.T, target, at string) bool {
	if os.Symlink(target, at) == nil {
		return true
	}
	if runtime.GOOS == "windows" { // junctions need no special rights
		return exec.Command("cmd", "/c", "mklink", "/J", at, target).Run() == nil
	}
	return false
}

func TestCantLeaveTheShare(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	write(t, filepath.Join(dir, "ok", "f.txt"), []byte("fine"))
	outside := filepath.Join(filepath.Dir(dir), "outside")
	write(t, filepath.Join(outside, "secret.txt"), []byte("TOPSECRET"))
	if !link(t, outside, filepath.Join(dir, "jump")) {
		t.Fatal("couldn't create a link to test with")
	}

	bad := []string{"..", "../outside/secret.txt", "ok/../../outside/secret.txt", "./ok", "/etc/passwd", "ok//f.txt", "ok/",
		"jump", "jump/secret.txt", "ok/\x00", trashDir, strings.ToUpper(trashDir), oldTrash, strings.Repeat("a/", 100) + "a"}
	if runtime.GOOS == "windows" {
		bad = append(bad, `..\outside\secret.txt`, `ok\..\..\outside\secret.txt`, `C:\Windows\win.ini`, `C:`, `\\localhost\c$`,
			`\\?\C:\Windows`, "ok/f.txt:stream", "ok/f.txt::$DATA", "NUL", "con.txt", "COM1", "ok/f.txt.", "ok /f.txt", "ok./f.txt")
	}
	routes := []string{"GET /v1/list", "GET /v1/file", "PUT /v1/file", "POST /v1/mkdir", "POST /v1/delete"}
	for _, p := range bad {
		for _, r := range routes {
			m, u, _ := strings.Cut(r, " ")
			if p == "jump" && u == "/v1/delete" {
				continue // moves the link itself, not what it points to
			}
			c, body := raw(t, a, b, m, u, url.Values{"share": {id}, "path": {p}, "name": {"planted"}, "size": {"0"}, "mod": {"0"}}, "")
			if c == 200 || strings.Contains(body, "TOPSECRET") {
				t.Errorf("%s with path %q: %d %s", r, p, c, body)
			}
		}
	}
	if l, _ := os.ReadDir(outside); len(l) != 1 {
		t.Errorf("something was written outside the share: %v", l)
	}
	list, err := a.List(context.Background(), b.ID(), id, "")
	if err != nil || len(list) != 1 || list[0].Name != "ok" {
		t.Errorf("a link out of the share should not be listed: %v %v", list, err)
	}
	// The share's top folder can't be deleted.
	if a.Delete(b.ID(), id, "") == nil {
		t.Error("deleted the share itself")
	}
}

func TestUploadNamesAreMadeSafe(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	for _, name := range []string{"../evil", `..\evil`, "..", "", "a:b", "NUL", "com1.txt", "desktop.ini", "AUTORUN.INF", ".bunshare-trash", ".Burrow-trash", "x. ", "gpj\u202e.exe"} {
		got, err := a.Mkdir(context.Background(), b.ID(), id, "", name)
		if err != nil {
			t.Errorf("%q: %v", name, err)
			continue
		}
		if !windowsNameOK(got) || !nameOK(got) || strings.ContainsRune(got, '\u202e') || strings.EqualFold(got, "desktop.ini") || strings.EqualFold(got, "autorun.inf") {
			t.Errorf("%q became %q, which isn't safe", name, got)
		}
		if fi, err := os.Stat(filepath.Join(dir, got)); err != nil || !fi.IsDir() {
			t.Errorf("%q isn't inside the share", got)
		}
	}
	if l, _ := os.ReadDir(filepath.Dir(dir)); len(l) != 1 {
		t.Errorf("something escaped the share: %v", l)
	}
}

func TestHostileServerCantEscapeDownloads(t *testing.T) {
	quickRetries(t)
	a := newNode(t, "A")
	names := []string{"../evil.txt", `..\evil.txt`, "/evil.txt", `C:\evil.txt`, "a:b", "NUL", "fine.txt", "fine.txt", "FINE.TXT"}
	payload := []byte("data")
	sum := sha256.Sum256(payload)
	id, addr := hostile(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/list":
			var l []Entry
			if r.URL.Query().Get("path") == "top" {
				for _, n := range names {
					l = append(l, Entry{Name: n, Size: 4})
				}
				l = append(l, Entry{Name: "..", Dir: true}, Entry{Name: "../../up", Dir: true})
			} else {
				l = append(l, Entry{Name: "inner.txt", Size: 4})
			}
			writeJSON(w, l)
		case "/v1/file":
			w.Header().Set("X-Size", "4")
			w.Header().Set("Trailer", "X-Sha256")
			w.Write(payload)
			if strings.Contains(r.URL.Query().Get("path"), "liar") {
				w.Header().Set("X-Sha256", strings.Repeat("0", 64))
			} else {
				w.Header().Set("X-Sha256", hex.EncodeToString(sum[:]))
			}
		default:
			writeJSON(w, struct{}{})
		}
	})
	a.addPeer(id, "evil", addr)
	a.Download(id, "s", "", []Entry{{Name: "top", Dir: true}, {Name: "../../liar.txt", Size: 4}})
	var ok, bad bool
	for _, x := range waitTransfers(t, a) {
		ok = ok || (x.Name == "top" && x.State == Finished && x.Files == len(names)+2)
		bad = bad || (strings.Contains(x.Name, "liar") && x.State == Failed)
	}
	if !ok || !bad {
		t.Fatalf("unexpected result: %+v", a.Transfers())
	}
	dl := a.Config().DownloadDir
	for _, d := range []string{filepath.Dir(dl), dl} {
		l, _ := os.ReadDir(d)
		for _, e := range l {
			if n := e.Name(); n != "data" && n != "downloads" && n != "top" {
				t.Errorf("unexpected item %s in %s", n, d)
			}
		}
	}
	if got, _ := os.ReadFile(filepath.Join(dl, "top", "fine (2).txt")); !bytes.Equal(got, payload) {
		t.Error("a repeated name should be kept as a second copy")
	}
}

// --- moving files ---

func TestRoundTrip(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	big := make([]byte, 20<<20+123)
	rand.Read(big)
	src := t.TempDir()
	write(t, filepath.Join(src, "stuff", "big.bin"), big)
	write(t, filepath.Join(src, "stuff", "sub", "empty.txt"), nil)
	write(t, filepath.Join(src, "stuff", "sub", "naïve 日本.txt"), []byte("hi"))
	when := time.Date(2020, 5, 6, 7, 8, 9, 0, time.UTC)
	os.Chtimes(filepath.Join(src, "stuff", "big.bin"), when, when)

	a.Upload(b.ID(), id, "", []string{filepath.Join(src, "stuff"), filepath.Join(src, "stuff", "big.bin")})
	a.Upload(b.ID(), id, "", []string{filepath.Join(src, "stuff", "big.bin")})
	a.UploadStream(b.ID(), id, "", "stream.txt", func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("streamed")), nil })
	for _, x := range waitTransfers(t, a) {
		if x.State != Finished || x.Done != x.Total {
			t.Fatalf("%+v", x)
		}
	}
	for _, p := range []string{"stuff/big.bin", "big.bin", "big (2).bin"} {
		if got, _ := os.ReadFile(filepath.Join(dir, p)); !bytes.Equal(got, big) {
			t.Errorf("%s differs", p)
		}
	}
	if fi, _ := os.Stat(filepath.Join(dir, "stuff", "big.bin")); !fi.ModTime().Equal(when) {
		t.Errorf("modified time lost: %v", fi.ModTime())
	}

	a.Download(b.ID(), id, "", []Entry{{Name: "stuff", Dir: true}, {Name: "stream.txt", Size: 8}})
	a.Download(b.ID(), id, "stuff/sub", []Entry{{Name: "naïve 日本.txt", Size: 2}})
	for _, x := range waitTransfers(t, a) {
		if x.State != Finished {
			t.Fatalf("%+v", x)
		}
	}
	dl := a.Config().DownloadDir
	if got, _ := os.ReadFile(filepath.Join(dl, "stuff", "big.bin")); !bytes.Equal(got, big) {
		t.Error("download differs")
	}
	if got, err := os.ReadFile(filepath.Join(dl, "stuff", "sub", "empty.txt")); err != nil || len(got) != 0 {
		t.Error("empty file lost")
	}

	// Deleting is recoverable.
	if err := a.Delete(b.ID(), id, "stuff"); err != nil {
		t.Fatal(err)
	}
	kept, _ := filepath.Glob(filepath.Join(dir, trashDir, "* stuff", "big.bin"))
	if len(kept) != 1 {
		t.Error("deleted folder isn't in the trash")
	}
	left, _ := filepath.Glob(filepath.Join(dir, ".bunshare-*.part"))
	if len(left) != 0 {
		t.Errorf("leftover temp files: %v", left)
	}
}

func TestDamagedUploadLeavesNothing(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	for _, size := range []string{"4", "3", "5"} { // no checksum, too long, too short
		q := url.Values{"share": {id}, "path": {""}, "name": {"f"}, "size": {size}, "mod": {"0"}}
		if c, _ := raw(t, a, b, "PUT", "/v1/file", q, "data"); c == 200 {
			t.Errorf("accepted a bad upload with size %s", size)
		}
	}
	if l, _ := os.ReadDir(dir); len(l) != 0 {
		t.Errorf("left something behind: %v", l)
	}
}

func TestLosingAccessStopsARunningTransfer(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	block, feed := io.Pipe()
	a.UploadStream(b.ID(), id, "", "endless", func() (io.ReadCloser, error) { return block, nil })
	go func() {
		for {
			if _, err := feed.Write(make([]byte, 64<<10)); err != nil {
				return
			}
			time.Sleep(time.Millisecond)
		}
	}()
	for end := time.Now().Add(10 * time.Second); a.Transfers()[0].Done < 1<<20; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("upload never got going: %+v", a.Transfers()[0])
		}
	}
	if err := b.SetAccess(id, a.ID(), AccessRead); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	x := waitTransfers(t, a)[0]
	if x.State != Failed || time.Since(start) > 5*time.Second {
		t.Fatalf("%+v after %v", x, time.Since(start))
	}
	time.Sleep(200 * time.Millisecond)
	if l, _ := os.ReadDir(dir); len(l) != 0 {
		t.Errorf("left something behind: %v", l)
	}
}

// Changing a device's access cuts off what it is doing at that moment. That must
// not leave it with a dying connection that breaks whatever it does next.
func TestChangingAccessDoesntBreakTheNextRequest(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, _ := shareDir(t, b, a, AccessWrite)
	broken := 0
	for i := range 1000 {
		done := make(chan struct{})
		go func() { a.List(context.Background(), b.ID(), id, ""); close(done) }() // may be cut off
		time.Sleep(time.Duration(i%40) * 5 * time.Microsecond)
		b.grants.revoke(a.ID()) // what every access change does
		<-done
		// Nothing is there to delete, so anything but "gone" is a broken connection.
		if err := a.Delete(b.ID(), id, "nothing"); err == nil || !strings.Contains(err.Error(), "gone") {
			if broken++; broken < 4 {
				t.Errorf("round %d: %v", i, err)
			}
		}
	}
	if broken > 0 {
		t.Errorf("%d requests broken", broken)
	}
}

// --- discovery and storage ---

func TestFakeAnnouncements(t *testing.T) {
	a := newNode(t, "A")
	a.disc.seen = map[string]*Nearby{}
	a.disc.replied = map[netip.Addr]time.Time{}
	lan := netip.MustParseAddr("192.168.1.9")
	good := announcement{Bunshare: 1, ID: strings.Repeat("a", 52), Name: "x\n\u202e" + strings.Repeat("y", 500), Port: 1}
	send := func(m announcement, ip netip.Addr) { b, _ := json.Marshal(m); a.handleAnnouncement(b, ip) }

	a.handleAnnouncement([]byte("garbage"), lan)
	send(good, netip.MustParseAddr("8.8.8.8"))
	bad := good
	bad.ID = "../../x"
	send(bad, lan)
	bad = good
	bad.Port = 70000
	send(bad, lan)
	if len(a.Nearby()) != 0 {
		t.Fatal("accepted a bad announcement")
	}
	send(good, lan)
	if l := a.Nearby(); len(l) != 1 || len([]rune(l[0].Name)) > 40 || strings.ContainsAny(l[0].Name, "\n\u202e") {
		t.Fatalf("%+v", l)
	}
	for i := range 2000 {
		h := sha256.Sum256([]byte{byte(i), byte(i >> 8)})
		good.ID = strings.Map(func(r rune) rune {
			if r < 'a' {
				return r - '0' + 'g'
			}
			return r
		}, hex.EncodeToString(h[:])[:52])
		send(good, lan)
	}
	if len(a.Nearby()) > maxSeen {
		t.Fatal("a flood of fake devices uses unlimited memory")
	}
}

func TestIdentityAndSettingsPersist(t *testing.T) {
	dir := t.TempDir()
	a, err := LoadIdentity(dir)
	if err != nil {
		t.Fatal(err)
	}
	b, err := LoadIdentity(dir)
	if err != nil || a.ID != b.ID || !validID(a.ID) {
		t.Fatalf("identity changed: %v", err)
	}
	if runtime.GOOS == "windows" {
		if f, _ := os.ReadFile(filepath.Join(dir, "identity.key")); len(f) <= 32 {
			t.Error("key is stored unencrypted")
		}
	} else if fi, _ := os.Stat(filepath.Join(dir, "identity.key")); fi.Mode().Perm() != 0o600 {
		t.Errorf("key is readable by others: %v", fi.Mode())
	}
	write(t, filepath.Join(dir, "config.json"), []byte("{broken"))
	if _, err := OpenStore(dir, Config{}); err == nil {
		t.Error("damaged settings were silently replaced")
	}
}

// --- bad connections ---

func quickRetries(t *testing.T) {
	old := retryWaits
	retryWaits = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { retryWaits = old })
}

func TestDeadAddressesDontSlowConnecting(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	// 192.0.2.x is reserved for documentation: nothing ever answers there.
	c := a.newClient(b.ID(), func() []string {
		return append([]string{"192.0.2.1:1", "192.0.2.2:1", "192.0.2.3:1", "192.0.2.4:1"}, b.addrT()...)
	})
	start := time.Now()
	if err := c.call(context.Background(), "/v1/ping", nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("took %v", d)
	}
	c.close()
	start = time.Now() // now the working address is known
	if err := c.call(context.Background(), "/v1/ping", nil, nil, nil); err != nil || time.Since(start) > 200*time.Millisecond {
		t.Fatalf("%v after %v", err, time.Since(start))
	}
}

func TestDownloadSurvivesDroppedConnections(t *testing.T) {
	quickRetries(t)
	a := newNode(t, "A")
	payload := bytes.Repeat([]byte("x"), 1<<20)
	sum := sha256.Sum256(payload)
	var lists, files atomic.Int32
	id, addr := hostile(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/list":
			if lists.Add(1) <= 2 {
				panic(http.ErrAbortHandler)
			}
			writeJSON(w, []Entry{{Name: "big", Size: 1 << 20}})
		case "/v1/file":
			w.Header().Set("X-Size", "1048576")
			w.Header().Set("Trailer", "X-Sha256")
			if files.Add(1) <= 2 {
				w.Write(payload[:500_000])
				w.(http.Flusher).Flush()
				panic(http.ErrAbortHandler)
			}
			w.Write(payload)
			w.Header().Set("X-Sha256", hex.EncodeToString(sum[:]))
		}
	})
	a.addPeer(id, "flaky", addr)
	a.Download(id, "s", "", []Entry{{Name: "top", Dir: true}})
	x := waitTransfers(t, a)[0]
	if x.State != Finished || x.Done != x.Total || x.Done != 1<<20 || !x.Sized {
		t.Fatalf("%+v", x)
	}
	if l, _ := os.ReadDir(filepath.Join(a.Config().DownloadDir, "top")); len(l) != 1 {
		t.Fatalf("leftovers: %v", l)
	}
}

func TestLostAnswerDoesntDuplicateAnUpload(t *testing.T) {
	quickRetries(t)
	a := newNode(t, "A")
	src := filepath.Join(t.TempDir(), "f.txt")
	write(t, src, []byte("data"))
	fi, _ := os.Stat(src)
	var puts atomic.Int32
	id, addr := hostile(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == "PUT":
			puts.Add(1)
			io.Copy(io.Discard, r.Body)
			panic(http.ErrAbortHandler) // stored, but the answer is lost
		case r.URL.Path == "/v1/list":
			writeJSON(w, []Entry{{Name: "f.txt", Size: 4, ModTime: fi.ModTime()}})
		}
	})
	a.addPeer(id, "flaky", addr)
	a.Upload(id, "s", "", []string{src})
	if x := waitTransfers(t, a)[0]; x.State != Finished || x.Done != 4 || puts.Load() != 1 {
		t.Fatalf("%+v, sent %d times", x, puts.Load())
	}
}

func TestFailureIsReportedAndOrderIsByName(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	var items []Entry
	for _, n := range []string{"photo 10", "Photo 2", "apple", "photo 1"} {
		write(t, filepath.Join(dir, n), []byte("x"))
		items = append(items, Entry{Name: n, Size: 1})
	}
	failed := make(chan bool, 9)
	a.OnTransferFailed = func() { failed <- true }
	a.Download(b.ID(), id, "", append(items, Entry{Name: "missing", Size: 1}))
	var names []string
	for _, x := range waitTransfers(t, a) {
		names = append(names, x.Name)
		if (x.State == Failed) != (x.Name == "missing") {
			t.Errorf("%+v", x)
		}
	}
	if got := strings.Join(names, ","); got != "apple,missing,photo 1,Photo 2,photo 10" {
		t.Errorf("order: %s", got)
	}
	select {
	case <-failed:
	case <-time.After(5 * time.Second):
		t.Error("failure wasn't reported")
	}
	if a.Moved() != 4 {
		t.Errorf("counted %d bytes", a.Moved())
	}
}

// Copies from when the app was called Burrow announce themselves by that name,
// look for it in others, and use it to work out the pairing code.
func TestWorksWithOldCopies(t *testing.T) {
	if s := string(newNode(t, "a").announcement(false)); !strings.Contains(s, `"burrow":1`) {
		t.Errorf("announcement %s", s)
	}
	old := func(label string, parts ...string) []byte {
		h := sha256.New()
		for _, p := range append([]string{label}, parts...) {
			binary.Write(h, binary.BigEndian, uint32(len(p)))
			io.WriteString(h, p)
		}
		return h.Sum(nil)
	}
	if !bytes.Equal(pairCommit("A", "B", []byte("nb")), old("burrow pair commit v1", "A", "B", "nb")) {
		t.Error("the pairing commitment changed")
	}
	n := binary.BigEndian.Uint64(old("burrow pair code v1", "A", "B", "na", "nb")) % 1_000_000
	if got := pairCode("A", "B", []byte("na"), []byte("nb")); got != fmt.Sprintf("%03d %03d", n/1000, n%1000) {
		t.Errorf("the pairing code changed: %s", got)
	}
}

// Paths from a file picker or a drop can have forward slashes on Windows.
func TestUploadedFolderKeepsItsShape(t *testing.T) {
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	src := t.TempDir()
	write(t, filepath.Join(src, "top", "sub", "f.txt"), []byte("x"))
	for _, p := range []string{src + "/top", src + "/top/", src + "//./top", filepath.Join(src, "top")} {
		a.Upload(b.ID(), id, "", []string{p})
		waitTransfers(t, a)
	}
	for _, name := range []string{"top", "top (2)", "top (3)", "top (4)"} {
		if _, err := os.Stat(filepath.Join(dir, name, "sub", "f.txt")); err != nil {
			t.Error(err)
		}
	}
	if l, _ := os.ReadDir(dir); len(l) != 4 {
		t.Errorf("%v", l)
	}
}
