package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	chunk        = 256 << 10
	stallTimeout = 90 * time.Second
	maxConns     = 256
	maxConnsIP   = 48
)

// isLocal accepts only addresses that can't come from the internet.
func isLocal(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsPrivate() || a.IsLoopback() || a.IsLinkLocalUnicast()
}

func addrOf(a net.Addr) netip.Addr {
	ap, err := netip.ParseAddrPort(a.String())
	if err != nil {
		return netip.Addr{}
	}
	return ap.Addr().Unmap()
}

// lanListener drops internet connections and caps how many one device can hold
// before a single byte is parsed.
type lanListener struct {
	net.Listener
	mu    sync.Mutex
	total int
	perIP map[netip.Addr]int
}

func (l *lanListener) Accept() (net.Conn, error) {
	for {
		c, err := l.Listener.Accept()
		if err != nil {
			return nil, err
		}
		ip := addrOf(c.RemoteAddr())
		l.mu.Lock()
		ok := isLocal(ip) && l.total < maxConns && l.perIP[ip] < maxConnsIP
		if ok {
			l.total++
			l.perIP[ip]++
		}
		l.mu.Unlock()
		if !ok {
			c.Close()
			continue
		}
		return &lanConn{Conn: c, release: sync.OnceFunc(func() {
			l.mu.Lock()
			defer l.mu.Unlock()
			l.total--
			if l.perIP[ip]--; l.perIP[ip] <= 0 {
				delete(l.perIP, ip)
			}
		})}, nil
	}
}

type lanConn struct {
	net.Conn
	release func()
}

func (c *lanConn) Close() error { c.release(); return c.Conn.Close() }

// grants cancels whatever a device is doing the moment its access changes.
type grants struct {
	mu sync.Mutex
	m  map[string]*grant
}
type grant struct {
	ctx    context.Context
	cancel context.CancelFunc
}

func (g *grants) get(id string) context.Context {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]*grant{}
	}
	e := g.m[id]
	if e == nil {
		ctx, cancel := context.WithCancel(context.Background())
		e = &grant{ctx, cancel}
		g.m[id] = e
	}
	return e.ctx
}

// revoke cuts off one device, or every device if id is empty. Permissions must
// already have changed, so that a retry meets the new rules.
func (g *grants) revoke(id string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	for k, e := range g.m {
		if id == "" || k == id {
			e.cancel()
			delete(g.m, k)
		}
	}
}

func (n *Node) handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			httpError(w, http.StatusForbidden, "no device key")
			return
		}
		peerID := idOf(r.TLS.PeerCertificates[0])
		if n.store.Get().Paused {
			httpError(w, http.StatusServiceUnavailable, "sharing is paused on that device")
			return
		}
		if strings.HasPrefix(r.URL.Path, "/pair/") {
			n.servePairing(w, r, peerID)
			return
		}
		// Take the grant before checking permissions: if they change in
		// between, the grant is already cancelled.
		ctx := n.grants.get(peerID)
		if n.store.Get().Peer(peerID) == nil {
			httpError(w, http.StatusForbidden, "not paired")
			return
		}
		rc := http.NewResponseController(w)
		cut := make(chan struct{})
		stop := context.AfterFunc(ctx, func() {
			defer close(cut)
			rc.SetReadDeadline(time.Now())
			rc.SetWriteDeadline(time.Now())
		})
		defer func() {
			if !stop() {
				// Close the connection. Kept open, it would break whatever this
				// device asks for next, even something it may still do.
				<-cut
				panic(http.ErrAbortHandler)
			}
		}()
		n.notePeerAddr(peerID, r)
		n.servePeer(w, r.WithContext(ctx), rc, peerID)
	})
}

func (n *Node) servePairing(w http.ResponseWriter, r *http.Request, peerID string) {
	if r.Method != http.MethodPost {
		httpError(w, http.StatusMethodNotAllowed, "bad request")
		return
	}
	switch r.URL.Path {
	case "/pair/start":
		n.handlePairStart(w, r, peerID)
	case "/pair/nonce":
		n.handlePairNonce(w, r, peerID)
	case "/pair/confirm", "/pair/cancel":
		var none struct{}
		if !readJSON(w, r, &none) {
			return
		}
		if r.URL.Path == "/pair/confirm" {
			n.handlePairConfirm(w, r, peerID)
		} else {
			n.handlePairCancel(w, r, peerID)
		}
	default:
		httpError(w, http.StatusNotFound, "not found")
	}
}

type RemoteShare struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Write bool   `json:"write"`
}

type nameMsg struct {
	Name string `json:"name"`
}

func (n *Node) servePeer(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, peerID string) {
	route := r.Method + " " + r.URL.Path
	switch route {
	case "GET /v1/ping":
		writeJSON(w, nameMsg{n.store.Get().Name})
		return
	case "GET /v1/shares":
		out := []RemoteShare{}
		for _, s := range n.store.Get().Shares {
			if a := s.Access[peerID]; a == AccessRead || a == AccessWrite {
				out = append(out, RemoteShare{ID: s.ID, Name: s.Name, Write: a == AccessWrite})
			}
		}
		writeJSON(w, out)
		return
	case "GET /v1/list", "GET /v1/file", "PUT /v1/file", "POST /v1/mkdir", "POST /v1/delete":
	default:
		httpError(w, http.StatusNotFound, "not found")
		return
	}

	q := r.URL.Query()
	cfg := n.store.Get()
	share := cfg.Share(q.Get("share"))
	// A share this device has no access to looks the same as one that doesn't
	// exist.
	if share == nil || (share.Access[peerID] != AccessRead && share.Access[peerID] != AccessWrite) {
		httpError(w, http.StatusNotFound, "that shared folder isn't available any more")
		return
	}
	if r.Method != http.MethodGet && share.Access[peerID] != AccessWrite {
		httpError(w, http.StatusForbidden, "that shared folder is read-only for this device")
		return
	}
	root, err := os.OpenRoot(share.Path)
	if err != nil {
		httpError(w, http.StatusNotFound, "that shared folder isn't available right now")
		return
	}
	defer root.Close()
	p, err := resolve(root, q.Get("path"))
	if err != nil {
		n.logf("BLOCKED bad path from %s in %q: %q", n.peerName(peerID), share.Name, q.Get("path"))
		httpError(w, http.StatusBadRequest, err.Error())
		return
	}

	switch route {
	case "GET /v1/list":
		list, err := listDir(root, p)
		if err != nil {
			n.fileError(w, err)
			return
		}
		writeJSON(w, list)

	case "GET /v1/file":
		n.sendFile(w, r, rc, root, p)

	case "PUT /v1/file":
		size, err1 := strconv.ParseInt(q.Get("size"), 10, 64)
		ms, err2 := strconv.ParseInt(q.Get("mod"), 10, 64)
		if err1 != nil || err2 != nil || size < -1 {
			httpError(w, http.StatusBadRequest, "bad request")
			return
		}
		var mod time.Time
		if ms > 0 {
			mod = time.UnixMilli(ms)
		}
		body := &rollingReader{r: r.Body, ctx: r.Context(), extend: rc.SetReadDeadline}
		name, err := receive(root, p, q.Get("name"), body, size, mod, func(h hash.Hash) bool { return sumMatches(h, r.Trailer.Get("X-Sha256")) })
		if err != nil {
			n.fileError(w, err)
			return
		}
		n.logf("%s uploaded %q to %q", n.peerName(peerID), name, share.Name)
		n.changed()
		writeJSON(w, nameMsg{name})

	case "POST /v1/mkdir":
		mk := mkdirUnique
		if q.Get("reuse") == "1" {
			mk = mkdirReuse
		}
		name, err := mk(root, p, q.Get("name"))
		if err != nil {
			n.fileError(w, err)
			return
		}
		writeJSON(w, nameMsg{name})

	case "POST /v1/delete":
		if err := trash(root, p); err != nil {
			n.fileError(w, err)
			return
		}
		n.logf("%s moved %q to the trash in %q", n.peerName(peerID), q.Get("path"), share.Name)
		writeJSON(w, struct{}{})
	}
}

func (n *Node) sendFile(w http.ResponseWriter, r *http.Request, rc *http.ResponseController, root *os.Root, p string) {
	f, fi, err := openRegular(root, p)
	if err != nil {
		n.fileError(w, err)
		return
	}
	defer f.Close()
	// Picking up a copy that was interrupted. The checksum covers what is sent.
	left := fi.Size()
	if s := r.URL.Query().Get("offset"); s != "" {
		off, err := strconv.ParseInt(s, 10, 64)
		if err != nil || off < 0 || off > left {
			n.fileError(w, errBadPath)
			return
		}
		if _, err := f.Seek(off, io.SeekStart); err != nil {
			n.fileError(w, err)
			return
		}
		left -= off
		w.Header().Set("X-Offset", s)
	}
	h := sha256.New()
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("X-Size", strconv.FormatInt(fi.Size(), 10))
	w.Header().Set("X-Modified", strconv.FormatInt(fi.ModTime().UnixMilli(), 10))
	w.Header().Set("Trailer", "X-Sha256")
	src := io.TeeReader(io.LimitReader(f, left), h)
	buf := make([]byte, chunk)
	for {
		rc.SetWriteDeadline(time.Now().Add(stallTimeout))
		if r.Context().Err() != nil {
			panic(http.ErrAbortHandler)
		}
		c, err := src.Read(buf)
		if c > 0 {
			if _, werr := w.Write(buf[:c]); werr != nil {
				panic(http.ErrAbortHandler)
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil { // cut the connection, so it can't look complete
			panic(http.ErrAbortHandler)
		}
	}
	w.Header().Set("X-Sha256", hex.EncodeToString(h.Sum(nil)))
}

// rollingReader gives up on a sender that stalls or loses its permission.
type rollingReader struct {
	r      io.Reader
	ctx    context.Context
	extend func(time.Time) error
}

func (r *rollingReader) Read(b []byte) (int, error) {
	r.extend(time.Now().Add(stallTimeout))
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(b)
}

// fileError hides local paths: the other device only learns what went wrong.
func (n *Node) fileError(w http.ResponseWriter, err error) {
	code, msg := http.StatusInternalServerError, "the other device couldn't do that"
	switch {
	case errors.Is(err, errCorrupt), errors.Is(err, errBadPath), errors.Is(err, errTooMany):
		code, msg = http.StatusBadRequest, err.Error()
	case errors.Is(err, os.ErrNotExist):
		code, msg = http.StatusNotFound, "that file or folder is gone"
	case errors.Is(err, os.ErrPermission):
		code, msg = http.StatusForbidden, "the other device isn't allowed to open that itself"
	}
	n.logf("request failed: %v", err)
	httpError(w, code, msg)
}

type errMsg struct {
	Error string `json:"error"`
}

func httpError(w http.ResponseWriter, code int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(errMsg{msg})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(10 * time.Second))
	b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4096))
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		httpError(w, http.StatusBadRequest, "bad request")
		return false
	}
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	return true
}
