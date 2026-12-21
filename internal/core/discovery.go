package core

import (
	"context"
	"encoding/json"
	"net"
	"net/netip"
	"sort"
	"strconv"
	"sync"
	"time"

	"golang.org/x/net/ipv4"
)

// Discovery only answers "who might be here, and where". Anyone can fake these
// packets, so nothing is trusted because of them: an address is just something
// to try, and the key check in client.go decides.

const (
	discoveryPort = 47801
	announceEvery = 10 * time.Second
	forgetAfter   = 35 * time.Second
	maxSeen       = 200
)

var discoveryGroup = net.IPv4(239, 255, 71, 80)

// The app was called Burrow until 1.0. Older copies still look for that name in
// announcements, in the X-Burrow-Port header and in the pairing code's hash, so
// changing it there would cut them off.
type announcement struct {
	Bunshare int    `json:"burrow"`
	ID       string `json:"id"`
	Name     string `json:"name"`
	Port     int    `json:"port"`
	Ask      bool   `json:"ask,omitempty"`
}

type Nearby struct {
	ID, Name string
	Addrs    []string // newest first
	Last     time.Time
}

type discovery struct {
	mu      sync.Mutex
	pc      *ipv4.PacketConn
	seen    map[string]*Nearby
	replied map[netip.Addr]time.Time
}

func (n *Node) startDiscovery(ctx context.Context) error {
	lc := net.ListenConfig{Control: reuseAddr}
	conn, err := lc.ListenPacket(ctx, "udp4", ":"+strconv.Itoa(discoveryPort))
	if err != nil {
		return err
	}
	d := &n.disc
	d.mu.Lock()
	d.pc = ipv4.NewPacketConn(conn)
	d.seen = map[string]*Nearby{}
	d.replied = map[netip.Addr]time.Time{}
	d.mu.Unlock()
	d.pc.SetMulticastTTL(1)
	d.pc.SetMulticastLoopback(true)
	context.AfterFunc(ctx, func() { conn.Close() })
	go n.discoveryRead(ctx)
	go func() {
		t := time.NewTicker(announceEvery)
		defer t.Stop()
		for ask := true; ; ask = false {
			n.announce(ask)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
			n.forget()
		}
	}()
	return nil
}

func (n *Node) announcement(ask bool) []byte {
	cfg := n.store.Get()
	if cfg.Paused {
		return nil
	}
	b, _ := json.Marshal(announcement{Bunshare: 1, ID: n.ident.ID, Name: cfg.Name, Port: n.Port(), Ask: ask})
	return b
}

// Refresh asks every device on the network to announce itself now.
func (n *Node) Refresh() {
	n.announce(true)
	n.pingAll()
}

func (n *Node) announce(ask bool) {
	msg := n.announcement(ask)
	n.disc.mu.Lock()
	defer n.disc.mu.Unlock()
	if msg == nil || n.disc.pc == nil {
		return
	}
	ifs, _ := net.Interfaces()
	for _, ifi := range ifs {
		if ifi.Flags&net.FlagUp == 0 {
			continue
		}
		addrs, _ := ifi.Addrs()
		for _, a := range addrs {
			ipn, ok := a.(*net.IPNet)
			if !ok || ipn.IP.To4() == nil {
				continue
			}
			ip, _ := netip.AddrFromSlice(ipn.IP.To4())
			if !isLocal(ip) {
				continue
			}
			if ifi.Flags&net.FlagMulticast != 0 {
				// Joining again is harmless, and picks up adapters that appear later.
				n.disc.pc.JoinGroup(&ifi, &net.UDPAddr{IP: discoveryGroup})
				if n.disc.pc.SetMulticastInterface(&ifi) == nil {
					n.disc.pc.WriteTo(msg, nil, &net.UDPAddr{IP: discoveryGroup, Port: discoveryPort})
				}
			}
			// Some Wi-Fi routers drop multicast, so also use plain broadcast.
			if ifi.Flags&net.FlagBroadcast != 0 && len(ipn.Mask) == 4 {
				bc := ip.As4()
				for i := range bc {
					bc[i] |= ^ipn.Mask[i]
				}
				n.disc.pc.WriteTo(msg, nil, &net.UDPAddr{IP: net.IP(bc[:]), Port: discoveryPort})
			}
			break
		}
	}
}

func (n *Node) discoveryRead(ctx context.Context) {
	buf := make([]byte, 2048)
	for {
		c, _, src, err := n.disc.pc.ReadFrom(buf)
		if ctx.Err() != nil {
			return
		}
		if err != nil { // Windows reports unreachable targets here
			time.Sleep(50 * time.Millisecond)
			continue
		}
		n.handleAnnouncement(buf[:c], addrOf(src))
	}
}

func validID(s string) bool {
	if len(s) != 52 {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '2' && r <= '7') {
			return false
		}
	}
	return true
}

func (n *Node) handleAnnouncement(b []byte, ip netip.Addr) {
	var m announcement
	if json.Unmarshal(b, &m) != nil || m.Bunshare != 1 || !validID(m.ID) || m.ID == n.ident.ID ||
		m.Port < 1 || m.Port > 65535 || !isLocal(ip) {
		return
	}
	addr := netip.AddrPortFrom(ip, uint16(m.Port)).String()
	d := &n.disc
	now := time.Now()
	d.mu.Lock()
	s := d.seen[m.ID]
	isNew := s == nil
	if isNew {
		if len(d.seen) >= maxSeen {
			d.mu.Unlock()
			return
		}
		s = &Nearby{ID: m.ID}
		d.seen[m.ID] = s
	}
	s.Name, s.Last = cleanName(m.Name), now
	// Keep a few addresses: a faked packet can then add a bad one, but can't
	// push the real one out for long.
	addrs := []string{addr}
	for _, a := range s.Addrs {
		if a != addr && len(addrs) < 4 {
			addrs = append(addrs, a)
		}
	}
	s.Addrs = addrs
	reply := m.Ask && now.Sub(d.replied[ip]) > time.Second
	if reply {
		if len(d.replied) > 1000 {
			clear(d.replied)
		}
		d.replied[ip] = now
	}
	pc := d.pc
	d.mu.Unlock()

	if reply && pc != nil {
		if msg := n.announcement(false); msg != nil {
			pc.WriteTo(msg, nil, net.UDPAddrFromAddrPort(netip.AddrPortFrom(ip, discoveryPort)))
		}
	}
	if isNew {
		if n.store.cfgHasPeer(m.ID) {
			go n.ping(m.ID)
		}
		n.changed()
	}
}

func (n *Node) forget() {
	d := &n.disc
	d.mu.Lock()
	gone := false
	for id, s := range d.seen {
		if time.Since(s.Last) > forgetAfter {
			delete(d.seen, id)
			gone = true
		}
	}
	d.mu.Unlock()
	if gone {
		n.changed()
	}
}

// Nearby lists devices that announced themselves and aren't paired yet.
func (n *Node) Nearby() []Nearby {
	cfg := n.store.Get()
	n.disc.mu.Lock()
	defer n.disc.mu.Unlock()
	var out []Nearby
	for id, s := range n.disc.seen {
		if cfg.Peer(id) == nil {
			c := *s
			c.Addrs = append([]string(nil), s.Addrs...)
			out = append(out, c)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name+out[i].ID < out[j].Name+out[j].ID })
	return out
}

func (n *Node) seenAddrs(id string) []string {
	n.disc.mu.Lock()
	defer n.disc.mu.Unlock()
	if s := n.disc.seen[id]; s != nil {
		return append([]string(nil), s.Addrs...)
	}
	return nil
}
