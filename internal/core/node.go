package core

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Options struct {
	DataDir     string
	Name        string // used on first run only
	Port        int    // used on first run only; 0 means DefaultPort
	DownloadDir string // used on first run only
	Log         *log.Logger
	Loopback    bool // for tests: only reachable from this computer, no discovery
}

// Node is one running copy of Bunshare.
type Node struct {
	// Set before Start. They are called from background goroutines.
	OnChange         func()
	OnPairRequest    func(*PairRequest)
	OnTransferFailed func()

	store  *Store
	ident  *Identity
	dir    string
	log    *log.Logger
	pair   pairing
	grants grants
	disc   discovery
	xfer   transfers

	ctx    context.Context
	cancel context.CancelFunc
	srv    *http.Server
	port   int

	loopback bool

	mu      sync.Mutex
	clients map[string]*peerClient
	status  map[string]Status
	misses  map[string]int // pings in a row without an answer
}

// Status is what we last heard from a paired device, over a verified
// connection.
type Status struct {
	Online bool
	Note   string
}

func New(o Options) (*Node, error) {
	if o.Port == 0 {
		o.Port = DefaultPort
	}
	st, err := OpenStore(o.DataDir, Config{Name: cleanName(o.Name), Port: o.Port, DownloadDir: o.DownloadDir})
	if err != nil {
		return nil, err
	}
	id, err := LoadIdentity(o.DataDir)
	if err != nil {
		return nil, err
	}
	n := &Node{store: st, ident: id, dir: o.DataDir, log: o.Log, loopback: o.Loopback,
		clients: map[string]*peerClient{}, status: map[string]Status{}, misses: map[string]int{}}
	n.ctx, n.cancel = context.WithCancel(context.Background())
	return n, nil
}

func (n *Node) ID() string     { return n.ident.ID }
func (n *Node) Config() Config { return n.store.Get() }
func (n *Node) Port() int      { n.mu.Lock(); defer n.mu.Unlock(); return n.port }

// Start begins listening. A discovery problem is returned as a warning: the
// app still works with devices it already knows.
func (n *Node) Start() (warning, err error) {
	want := n.store.Get().Port
	// IPv4 only: "is this address local" has no reliable answer for IPv6.
	host := ""
	if n.loopback {
		host = "127.0.0.1"
	}
	ln, err := net.Listen("tcp4", net.JoinHostPort(host, strconv.Itoa(want)))
	if err != nil {
		return nil, fmt.Errorf("port %d is already in use by another program", want)
	}
	n.mu.Lock()
	n.port = ln.Addr().(*net.TCPAddr).Port
	n.mu.Unlock()
	n.srv = &http.Server{
		Handler:           n.handler(),
		TLSConfig:         n.ident.serverTLS(),
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       60 * time.Second,
		MaxHeaderBytes:    32 << 10,
		ErrorLog:          log.New(discard{}, "", 0), // strangers could flood it
	}
	go n.srv.ServeTLS(&lanListener{Listener: ln, perIP: map[netip.Addr]int{}}, "", "")
	if !n.loopback {
		if derr := n.startDiscovery(n.ctx); derr != nil {
			warning = fmt.Errorf("can't look for other devices: %w", derr)
		}
	}
	go func() {
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			n.pingAll()
			select {
			case <-n.ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
	n.logf("started on port %d", n.Port())
	return warning, nil
}

type discard struct{}

func (discard) Write(b []byte) (int, error) { return len(b), nil }

func (n *Node) Stop() {
	n.cancel()
	n.grants.revoke("")
	if n.srv != nil {
		n.srv.Close()
	}
}

func (n *Node) logf(f string, a ...any) {
	if n.log != nil {
		n.log.Printf(f, a...)
	}
}

func (n *Node) changed() {
	if n.OnChange != nil {
		n.OnChange()
	}
}

// lessFold sorts names the way people expect: upper and lower case together,
// and "photo 2" before "photo 10".
func lessFold(a, b string) bool {
	x, y := strings.ToLower(a), strings.ToLower(b)
	for x != "" && y != "" {
		if dx, dy := digits(x), digits(y); dx > 0 && dy > 0 {
			nx, ny := strings.TrimLeft(x[:dx], "0"), strings.TrimLeft(y[:dy], "0")
			if len(nx) != len(ny) {
				return len(nx) < len(ny)
			}
			if nx != ny {
				return nx < ny
			}
			x, y = x[dx:], y[dy:]
			continue
		}
		if x[0] != y[0] {
			return x[0] < y[0]
		}
		x, y = x[1:], y[1:]
	}
	if len(x) != len(y) {
		return x == ""
	}
	return a < b
}

func digits(s string) int {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	return i
}

// --- paired devices ---

func (s *Store) cfgHasPeer(id string) bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.cfg.Peer(id) != nil
}

func (n *Node) peerName(id string) string {
	cfg := n.store.Get()
	if p := cfg.Peer(id); p != nil {
		return p.Name
	}
	return "unknown device"
}

func (n *Node) addPeer(id, name, addr string) error {
	err := n.store.Update(func(c *Config) error {
		if p := c.Peer(id); p != nil {
			p.Name, p.Addr = name, addr
			return nil
		}
		c.Peers = append(c.Peers, Peer{ID: id, Name: name, Addr: addr, PairedAt: time.Now()})
		return nil
	})
	if err == nil {
		n.logf("paired with %s (%s)", name, id)
		n.changed()
		go n.ping(id)
	}
	return err
}

// Unpair removes a device, takes away its access to every share, and stops
// anything it is in the middle of.
func (n *Node) Unpair(id string) error {
	err := n.store.Update(func(c *Config) error {
		var keep []Peer
		for _, p := range c.Peers {
			if p.ID != id {
				keep = append(keep, p)
			}
		}
		c.Peers = keep
		for i := range c.Shares {
			delete(c.Shares[i].Access, id)
		}
		return nil
	})
	if err != nil {
		return err
	}
	n.grants.revoke(id)
	n.mu.Lock()
	if c := n.clients[id]; c != nil {
		c.close()
	}
	delete(n.clients, id)
	delete(n.status, id)
	n.mu.Unlock()
	n.logf("unpaired %s", id)
	n.changed()
	return nil
}

func (n *Node) client(id string) *peerClient {
	n.mu.Lock()
	defer n.mu.Unlock()
	c := n.clients[id]
	if c == nil {
		c = n.newClient(id, func() []string {
			addrs := n.seenAddrs(id)
			cfg := n.store.Get()
			if p := cfg.Peer(id); p != nil && p.Addr != "" {
				for _, a := range addrs {
					if a == p.Addr {
						return addrs
					}
				}
				addrs = append(addrs, p.Addr)
			}
			return addrs
		})
		n.clients[id] = c
	}
	return c
}

func (n *Node) Status(id string) Status {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.status[id]
}

func (n *Node) pingAll() {
	for _, p := range n.store.Get().Peers {
		go n.ping(p.ID)
	}
}

func (n *Node) ping(id string) {
	ctx, cancel := context.WithTimeout(n.ctx, 10*time.Second)
	defer cancel()
	c := n.client(id)
	var m nameMsg
	err := c.call(ctx, "/v1/ping", nil, nil, &m)
	if n.ctx.Err() != nil || !n.store.cfgHasPeer(id) {
		return
	}
	st := Status{Online: err == nil}
	var ae *apiError
	switch {
	case errors.As(err, &ae) && ae.msg == "not paired":
		st.Note = "It removed this device. Pair again to reconnect."
	case errors.As(err, &ae):
		st.Note = ae.msg
	case errors.Is(err, ErrWrongDevice):
		st.Note = "A different device answered at its address."
	}
	n.mu.Lock()
	if err == nil || ae != nil {
		n.misses[id] = 0
	} else if n.misses[id]++; n.misses[id] == 1 && n.status[id].Online {
		st = n.status[id] // one late answer on a busy network isn't offline
	}
	changed := n.status[id] != st
	n.status[id] = st
	n.mu.Unlock()
	if err == nil {
		name, addr := cleanName(m.Name), c.lastAddr()
		cfg := n.store.Get()
		if p := cfg.Peer(id); p != nil && (p.Name != name || p.Addr != addr) {
			changed = true
			n.store.Update(func(c *Config) error {
				if p := c.Peer(id); p != nil {
					p.Name, p.Addr = name, addr
				}
				return nil
			})
		}
	}
	if changed {
		n.changed()
	}
}

func hostPort(remote string, port int) string {
	ap, err := netip.ParseAddrPort(remote)
	if err != nil || port < 1 || port > 65535 {
		return ""
	}
	return netip.AddrPortFrom(ap.Addr().Unmap(), uint16(port)).String()
}

// notePeerAddr learns where a paired device is when it contacts us, which helps
// when discovery is blocked in one direction.
func (n *Node) notePeerAddr(id string, r *http.Request) {
	port, _ := strconv.Atoi(r.Header.Get("X-Burrow-Port"))
	addr := hostPort(r.RemoteAddr, port)
	if addr == "" || n.Status(id).Online {
		return
	}
	cfg := n.store.Get()
	if p := cfg.Peer(id); p != nil && p.Addr != addr {
		n.store.Update(func(c *Config) error {
			if p := c.Peer(id); p != nil {
				p.Addr = addr
			}
			return nil
		})
		go n.ping(id)
	}
}

// --- shared folders ---

func (n *Node) AddShare(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	fi, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !fi.IsDir() {
		return "", errors.New("that's not a folder")
	}
	// Sharing Bunshare's own settings would let a device grant itself access or
	// copy this device's key.
	if overlaps(dir, n.dir) {
		return "", errors.New("that folder contains Bunshare's own settings and keys, so it can't be shared. Pick a more specific folder")
	}
	s := Share{ID: randHex(8), Name: cleanName(filepath.Base(dir)), Path: dir, Access: map[string]string{}}
	if vol := filepath.VolumeName(dir); strings.TrimRight(dir, `\/`) == vol && vol != "" {
		s.Name = "Drive " + strings.TrimSuffix(vol, ":")
	}
	err = n.store.Update(func(c *Config) error {
		for _, o := range c.Shares {
			if ofi, err := os.Stat(o.Path); err == nil && os.SameFile(ofi, fi) {
				return errors.New("that folder is already shared")
			}
		}
		c.Shares = append(c.Shares, s)
		return nil
	})
	if err != nil {
		return "", err
	}
	n.logf("shared folder added: %s", dir)
	n.changed()
	return s.ID, nil
}

func (n *Node) RemoveShare(id string) error {
	err := n.store.Update(func(c *Config) error {
		var keep []Share
		for _, s := range c.Shares {
			if s.ID != id {
				keep = append(keep, s)
			}
		}
		c.Shares = keep
		return nil
	})
	n.grants.revoke("")
	n.changed()
	return err
}

// SetAccess gives a paired device access to a share. Any level other than
// AccessRead or AccessWrite takes it away.
func (n *Node) SetAccess(shareID, peerID, level string) error {
	err := n.store.Update(func(c *Config) error {
		s := c.Share(shareID)
		if s == nil || c.Peer(peerID) == nil {
			return errors.New("that share or device no longer exists")
		}
		if level == AccessRead || level == AccessWrite {
			s.Access[peerID] = level
		} else {
			delete(s.Access, peerID)
		}
		return nil
	})
	if err != nil {
		return err
	}
	n.grants.revoke(peerID)
	n.logf("access to %s for %s is now %q", shareID, n.peerName(peerID), level)
	n.changed()
	return nil
}

// --- settings ---

func (n *Node) SetPaused(p bool) error {
	err := n.store.Update(func(c *Config) error { c.Paused = p; return nil })
	if err != nil {
		return err
	}
	if p {
		n.grants.revoke("")
		n.ClosePairing()
	} else {
		go n.Refresh()
	}
	n.changed()
	return nil
}

func (n *Node) SetName(name string) error {
	err := n.store.Update(func(c *Config) error { c.Name = cleanName(name); return nil })
	go n.announce(false)
	n.changed()
	return err
}

func (n *Node) SetDownloadDir(dir string) error {
	return n.store.Update(func(c *Config) error { c.DownloadDir = dir; return nil })
}

func (n *Node) SetSegoeFont(on bool) error {
	return n.store.Update(func(c *Config) error { c.SegoeFont = on; return nil })
}

func (n *Node) SetUpdateCheck(on bool) error {
	return n.store.Update(func(c *Config) error { c.NoUpdateCheck = !on; return nil })
}

func (n *Node) FinishSetup() error {
	return n.store.Update(func(c *Config) error { c.SetupDone = true; return nil })
}

// LocalAddrs lists this device's addresses on local networks.
func LocalAddrs() []string {
	var out []string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Addr().IsPrivate() {
			out = append(out, p.Addr().String())
		}
	}
	return out
}
