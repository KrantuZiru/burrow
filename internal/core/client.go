package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"sync"
	"time"
)

// peerClient talks to one device and will only ever accept that device's key.
type peerClient struct {
	mu    sync.Mutex
	id    string
	last  string
	addrs func() []string
	port  func() int
	tr    *http.Transport
	hc    *http.Client
}

func (n *Node) newClient(id string, addrs func() []string) *peerClient {
	c := &peerClient{id: id, addrs: addrs, port: n.Port}
	conf := n.ident.clientTLS(func(got string) error {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.id == "" {
			c.id = got
		}
		if c.id != got {
			return ErrWrongDevice
		}
		return nil
	})
	c.tr = &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dial(ctx, conf) },
		// No Proxy: traffic must stay on the local network.
		MaxIdleConnsPerHost:   maxRunning * filesAtOnce,
		IdleConnTimeout:       45 * time.Second,
		ExpectContinueTimeout: 10 * time.Second,
		WriteBufferSize:       64 << 10,
		ReadBufferSize:        64 << 10,
		DisableCompression:    true,
	}
	c.hc = &http.Client{Transport: c.tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return c
}

func (c *peerClient) peerID() string   { c.mu.Lock(); defer c.mu.Unlock(); return c.id }
func (c *peerClient) lastAddr() string { c.mu.Lock(); defer c.mu.Unlock(); return c.last }
func (c *peerClient) close()           { c.tr.CloseIdleConnections() }

var errSlow = errors.New("the other device took too long to answer")

var errUnreachable = errors.New("can't reach that device. Check that Bunshare is running on it and that its firewall allows Bunshare")

const (
	dialTimeout = 10 * time.Second
	dialStagger = 250 * time.Millisecond
)

// dial tries the known addresses almost at once and keeps the first that turns
// out to be the right device, starting with the one that worked last time.
// Addresses come from unauthenticated broadcasts, and a device can have dead
// ones (a VPN, say), so a wrong one is expected and must not cost time.
func (c *peerClient) dial(ctx context.Context, conf *tls.Config) (net.Conn, error) {
	addrs := c.addrs()
	last := c.lastAddr()
	sort.SliceStable(addrs, func(i, j int) bool { return addrs[i] == last && addrs[j] != last })
	if len(addrs) == 0 {
		return nil, errUnreachable
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel() // also stops the attempts that lost
	type result struct {
		conn net.Conn
		addr string
		err  error
	}
	results := make(chan result, len(addrs))
	for i, a := range addrs {
		go func() {
			select {
			case <-time.After(time.Duration(i) * dialStagger):
			case <-ctx.Done():
				results <- result{err: ctx.Err()}
				return
			}
			raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", a)
			if err != nil {
				results <- result{err: err}
				return
			}
			tc := tls.Client(raw, conf)
			if err := tc.HandshakeContext(ctx); err != nil {
				raw.Close()
				results <- result{err: err}
				return
			}
			results <- result{conn: tc, addr: a}
		}()
	}
	failure := errUnreachable
	for n := len(addrs); n > 0; n-- {
		r := <-results
		if r.err != nil {
			if errors.Is(r.err, ErrWrongDevice) {
				failure = ErrWrongDevice
			}
			continue
		}
		c.mu.Lock()
		c.last = r.addr
		c.mu.Unlock()
		go func(left int) { // a second one may have connected at the same moment
			for ; left > 0; left-- {
				if r := <-results; r.conn != nil {
					r.conn.Close()
				}
			}
		}(n - 1)
		return r.conn, nil
	}
	return nil, failure
}

// apiError is a refusal from the other device, as opposed to a lost connection.
type apiError struct {
	code int
	msg  string
}

func (e *apiError) Error() string { return e.msg }

func (c *peerClient) do(req *http.Request) (*http.Response, error) {
	req.Header.Set("X-Burrow-Port", strconv.Itoa(c.port()))
	resp, err := c.hc.Do(req)
	if err != nil {
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		if errors.Is(err, context.DeadlineExceeded) {
			err = errSlow
		}
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		defer resp.Body.Close()
		var m errMsg
		json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&m)
		if r := []rune(m.Error); len(r) > 200 {
			m.Error = string(r[:200])
		}
		if m.Error == "" {
			m.Error = fmt.Sprintf("the other device answered with error %d", resp.StatusCode)
		}
		return nil, &apiError{resp.StatusCode, m.Error}
	}
	return resp, nil
}

// call does a GET when in is nil and a POST otherwise.
func (c *peerClient) call(ctx context.Context, path string, q url.Values, in, out any) error {
	method, body := http.MethodGet, io.Reader(nil)
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		method, body = http.MethodPost, bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, "https://bunshare"+path+"?"+q.Encode(), body)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
	if errors.Is(err, context.DeadlineExceeded) {
		return errSlow
	}
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(b, out)
}

const (
	quickCall = 30 * time.Second // someone is looking at the window
	slowCall  = 2 * time.Minute  // part of a transfer, so the disk may be busy
)

func (n *Node) Shares(peerID string) ([]RemoteShare, error) {
	ctx, cancel := context.WithTimeout(n.ctx, quickCall)
	defer cancel()
	var out []RemoteShare
	err := n.client(peerID).call(ctx, "/v1/shares", nil, nil, &out)
	for i := range out {
		out[i].Name = cleanName(out[i].Name)
	}
	return out, err
}

func (n *Node) List(ctx context.Context, peerID, share, path string) ([]Entry, error) {
	return n.list(ctx, quickCall, peerID, share, path)
}

func (n *Node) list(ctx context.Context, limit time.Duration, peerID, share, path string) ([]Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	var out []Entry
	err := n.client(peerID).call(ctx, "/v1/list", url.Values{"share": {share}, "path": {path}}, nil, &out)
	return out, err
}

func (n *Node) Mkdir(ctx context.Context, peerID, share, dir, name string) (string, error) {
	return n.mkdir(ctx, quickCall, peerID, share, dir, name, false)
}

// mkdir with reuse accepts a folder that already exists, which makes it safe
// to repeat when an answer got lost.
func (n *Node) mkdir(ctx context.Context, limit time.Duration, peerID, share, dir, name string, reuse bool) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	q := url.Values{"share": {share}, "path": {dir}, "name": {name}}
	if reuse {
		q.Set("reuse", "1")
	}
	var out nameMsg
	err := n.client(peerID).call(ctx, "/v1/mkdir", q, struct{}{}, &out)
	return out.Name, err
}

func (n *Node) Delete(peerID, share, path string) error {
	ctx, cancel := context.WithTimeout(n.ctx, quickCall)
	defer cancel()
	return n.client(peerID).call(ctx, "/v1/delete", url.Values{"share": {share}, "path": {path}}, struct{}{}, nil)
}
