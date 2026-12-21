package core

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// These tests put an attacker between two paired devices, as someone on the
// same network could with a fake router or spoofed addresses.

// wire is a relay that sees every byte, and may change, drop or delay it.
type wire struct {
	addr string
	mu   sync.Mutex
	up   bytes.Buffer // from the device that connected
	down bytes.Buffer
	edit func(up bool, at int64, b []byte) bool // false cuts the connection
	wait time.Duration
	keep bool
}

func newWire(t testing.TB, to string) *wire {
	t.Helper()
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	w := &wire{addr: l.Addr().String()}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			s, err := net.Dial("tcp4", to)
			if err != nil {
				c.Close()
				continue
			}
			go w.relay(s, c, true)
			go w.relay(c, s, false)
		}
	}()
	return w
}

func (w *wire) relay(to, from net.Conn, up bool) {
	defer to.Close()
	defer from.Close()
	type packet struct {
		b   []byte
		due time.Time
	}
	line := make(chan packet, 4096)
	go func() {
		defer close(line)
		var at int64
		for {
			b := make([]byte, 64<<10)
			n, err := from.Read(b)
			b = b[:n]
			if n > 0 {
				w.mu.Lock()
				if w.keep {
					if up {
						w.up.Write(b)
					} else {
						w.down.Write(b)
					}
				}
				edit := w.edit
				w.mu.Unlock()
				if edit != nil && !edit(up, at, b) {
					return
				}
				at += int64(n)
				line <- packet{b, time.Now().Add(w.wait)}
			}
			if err != nil {
				return
			}
		}
	}()
	for p := range line {
		if d := time.Until(p.due); w.wait > 0 && d > 0 {
			time.Sleep(d)
		}
		if _, err := to.Write(p.b); err != nil {
			from.Close()
			for range line {
			}
			return
		}
	}
}

// through makes a reach b only by way of the attacker's address. Left alone, the
// two would soon find each other's real address again.
func through(t testing.TB, a, b *Node, addr string) {
	t.Helper()
	a.client(b.ID()).close()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.clients[b.ID()] = a.newClient(b.ID(), func() []string { return []string{addr} })
}

func TestMiddleSeesNothingReadable(t *testing.T) {
	a, b := newNode(t, "Laptop"), newNode(t, "Desktop")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	secret := strings.Repeat("the quick secret inside the file ", 4000)
	write(t, filepath.Join(dir, "secret-name.txt"), []byte(secret))
	w := newWire(t, b.addrT()[0])
	w.keep = true
	through(t, a, b, w.addr)

	if _, err := a.Shares(b.ID()); err != nil {
		t.Fatal(err)
	}
	a.Download(b.ID(), id, "", []Entry{{Name: "secret-name.txt", Size: int64(len(secret))}})
	mine := filepath.Join(t.TempDir(), "upload-name.txt")
	write(t, mine, []byte(secret))
	a.Upload(b.ID(), id, "", []string{mine})
	for _, x := range waitTransfers(t, a) {
		if x.State != Finished {
			t.Fatalf("%+v", x)
		}
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	seen := append(append([]byte{}, w.up.Bytes()...), w.down.Bytes()...)
	if len(seen) < 2*len(secret) {
		t.Fatalf("only %d bytes went through the middle", len(seen))
	}
	for _, s := range []string{"secret", "upload-name", "/v1/", "X-Sha256", "Laptop", "Desktop", a.ID(), b.ID(), id} {
		if bytes.Contains(seen, []byte(s)) {
			t.Errorf("%q can be read on the network", s)
		}
	}
}

// Changing even one bit must never give a wrong file, on either side.
func TestMiddleCantChangeAnything(t *testing.T) {
	quickRetries(t)
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	data := noise(3 << 20)
	write(t, filepath.Join(dir, "big.bin"), data)
	mine := filepath.Join(t.TempDir(), "mine.bin")
	write(t, mine, data)
	w := newWire(t, b.addrT()[0])
	through(t, a, b, w.addr)

	var hits, spot atomic.Int64
	for _, at := range []int64{0, 3, 40, 200, 700, 1500, 5000, 100_000, 1_500_000, 3_000_000} {
		for _, up := range []bool{true, false} {
			// Two tries are spoiled, then the attacker gives up.
			left := atomic.Int64{}
			left.Store(2)
			w.mu.Lock()
			w.edit = func(dir bool, from int64, b []byte) bool {
				if dir == up && at >= from && at < from+int64(len(b)) && left.Add(-1) >= 0 {
					b[at-from] ^= 1 << (spot.Add(1) % 8)
					hits.Add(1)
				}
				return true
			}
			w.mu.Unlock()
			a.client(b.ID()).close()
			a.Download(b.ID(), id, "", []Entry{{Name: "big.bin", Size: int64(len(data))}})
			a.client(b.ID()).close()
			waitTransfers(t, a)
			a.Upload(b.ID(), id, "", []string{mine})
			for _, x := range waitTransfers(t, a) {
				// A changed key looks like a different device, which isn't tried again.
				if x.State != Finished && x.Err != ErrWrongDevice.Error() {
					t.Errorf("byte %d, upwards %v: %+v", at, up, x)
				}
			}
			a.ClearTransfers()
		}
	}
	if hits.Load() < 20 {
		t.Fatalf("only changed %d bytes", hits.Load())
	}
	for _, d := range []string{dir, a.Config().DownloadDir} {
		files, _ := os.ReadDir(d)
		good := 0
		for _, f := range files {
			got, _ := os.ReadFile(filepath.Join(d, f.Name()))
			if !bytes.Equal(got, data) {
				t.Errorf("%s is damaged or left over: %d bytes", f.Name(), len(got))
			} else {
				good++
			}
		}
		t.Logf("%d changed bytes, %d good files", hits.Load(), good)
		if good == 0 {
			t.Error("nothing arrived once the attacker stopped")
		}
	}
}

// The attacker answers in b's place, and gets no further than the handshake.
func TestMiddleCantPretend(t *testing.T) {
	a, b, m := newNode(t, "a"), newNode(t, "b"), newNode(t, "m")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	write(t, filepath.Join(dir, "f.txt"), []byte("hi"))
	_, wrongKey, _ := ed25519.GenerateKey(rand.Reader)
	stolen := func(n *Node) tls.Certificate { // the public half can be copied by anyone
		return tls.Certificate{Certificate: n.ident.cert.Certificate, PrivateKey: wrongKey}
	}

	servers := map[string]*tls.Config{
		"own key":            m.ident.serverTLS(),
		"copied certificate": {Certificates: []tls.Certificate{stolen(b)}, NextProtos: []string{"http/1.1"}},
		"both certificates": {Certificates: []tls.Certificate{{
			Certificate: [][]byte{m.ident.cert.Certificate[0], b.ident.cert.Certificate[0]}, PrivateKey: m.ident.cert.PrivateKey}}},
		"old TLS": {Certificates: []tls.Certificate{b.ident.cert}, MaxVersion: tls.VersionTLS12}, // even with the real key
	}
	for name, conf := range servers {
		t.Run("server with "+name, func(t *testing.T) {
			var asked atomic.Int64
			l, err := tls.Listen("tcp4", "127.0.0.1:0", conf)
			if err != nil {
				t.Fatal(err)
			}
			srv := &http.Server{ErrorLog: log.New(io.Discard, "", 0), Handler: http.HandlerFunc(func(http.ResponseWriter, *http.Request) { asked.Add(1) })}
			go srv.Serve(l)
			defer srv.Close()
			through(t, a, b, l.Addr().String())
			if _, err := a.Shares(b.ID()); err == nil {
				t.Error("accepted")
			} else if strings.HasPrefix(name, "own") && !errors.Is(err, ErrWrongDevice) {
				t.Errorf("unclear reason: %v", err)
			}
			if asked.Load() != 0 {
				t.Error("the attacker was sent a request")
			}
		})
	}

	clients := map[string]*tls.Config{
		"own key":            {Certificates: []tls.Certificate{m.ident.cert}},
		"no key":             {},
		"copied certificate": {Certificates: []tls.Certificate{stolen(a)}},
		"both certificates": {Certificates: []tls.Certificate{{
			Certificate: [][]byte{m.ident.cert.Certificate[0], a.ident.cert.Certificate[0]}, PrivateKey: m.ident.cert.PrivateKey}}},
		"old TLS": {Certificates: []tls.Certificate{a.ident.cert}, MaxVersion: tls.VersionTLS12},
	}
	for name, conf := range clients {
		t.Run("client with "+name, func(t *testing.T) {
			conf.InsecureSkipVerify = true
			hc := &http.Client{Transport: &http.Transport{TLSClientConfig: conf}, Timeout: 10 * time.Second}
			defer hc.CloseIdleConnections()
			q := url.Values{"share": {id}, "path": {"f.txt"}}
			resp, err := hc.Get("https://" + b.addrT()[0] + "/v1/file?" + q.Encode())
			if err != nil {
				return // refused in the handshake
			}
			defer resp.Body.Close()
			body, _ := io.ReadAll(resp.Body)
			if resp.StatusCode == http.StatusOK || bytes.Contains(body, []byte("hi")) {
				t.Errorf("got %d %q", resp.StatusCode, body)
			}
		})
	}
}

// Recording a whole session and playing it back does nothing.
func TestMiddleCantReplay(t *testing.T) {
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	w := newWire(t, b.addrT()[0])
	w.keep = true
	through(t, a, b, w.addr)
	mine := filepath.Join(t.TempDir(), "once.txt")
	write(t, mine, []byte("once"))
	a.Upload(b.ID(), id, "", []string{mine})
	waitTransfers(t, a)
	w.mu.Lock()
	recorded := append([]byte{}, w.up.Bytes()...)
	w.mu.Unlock()
	if len(recorded) == 0 {
		t.Fatalf("nothing was recorded: %+v, addresses %v, attacker %s", a.Transfers(), a.client(b.ID()).addrs(), w.addr)
	}
	for range 5 {
		c, err := net.Dial("tcp4", b.addrT()[0])
		if err != nil {
			t.Fatal(err)
		}
		c.Write(recorded)
		c.SetReadDeadline(time.Now().Add(2 * time.Second))
		io.Copy(io.Discard, c)
		c.Close()
	}
	if l, _ := os.ReadDir(dir); len(l) != 1 {
		t.Errorf("there are %d files after replaying", len(l))
	}
}

// Pairing through an attacker who runs a full copy of the app towards each
// side: the two screens show different codes.
func TestMiddleCantPairUnnoticed(t *testing.T) {
	a, b := newNode(t, "a"), newNode(t, "b")
	toA, toB := newNode(t, "b"), newNode(t, "a") // the attacker's two faces
	same := 0
	for range 40 {
		shown := make(chan string, 1)
		b.OnPairRequest = func(r *PairRequest) { shown <- r.Code }
		toA.OnPairRequest = func(*PairRequest) {}
		toA.OpenPairing()
		b.OpenPairing()
		mine, err := a.StartPair(context.Background(), "", toA.addrT())
		if err != nil {
			t.Fatal(err)
		}
		theirs, err := toB.StartPair(context.Background(), "", b.addrT())
		if err != nil {
			t.Fatal(err)
		}
		if <-shown == mine.Code {
			same++
		}
		mine.Cancel()
		theirs.Cancel()
		// Starting from the ID seen in announcements, a refuses straight away.
	}
	if same > 0 {
		t.Errorf("the codes matched %d times", same)
	}
	if _, err := a.StartPair(context.Background(), b.ID(), toA.addrT()); !errors.Is(err, ErrWrongDevice) {
		t.Errorf("picked b in the list, reached the attacker: %v", err)
	}
	if len(a.Config().Peers)+len(b.Config().Peers) != 0 {
		t.Error("something was paired")
	}
}
