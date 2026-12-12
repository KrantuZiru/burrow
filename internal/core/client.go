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
		MaxIdleConnsPerHost:   4,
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

var errUnreachable = errors.New("can't reach that device. Check that Burrow is running on it and that its firewall allows Burrow")

// dial tries each known address. Addresses come from unauthenticated
// broadcasts, so a wrong one is expected and simply skipped.
func (c *peerClient) dial(ctx context.Context, conf *tls.Config) (net.Conn, error) {
	result := errUnreachable
	for _, a := range c.addrs() {
		conn, err := func() (net.Conn, error) {
			ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
			defer cancel()
			raw, err := (&net.Dialer{}).DialContext(ctx, "tcp", a)
			if err != nil {
				return nil, err
			}
			tc := tls.Client(raw, conf)
			if err := tc.HandshakeContext(ctx); err != nil {
				raw.Close()
				return nil, err
			}
			return tc, nil
		}()
		if err == nil {
			c.mu.Lock()
			c.last = a
			c.mu.Unlock()
			return conn, nil
		}
		if errors.Is(err, ErrWrongDevice) {
			result = ErrWrongDevice
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
	}
	return nil, result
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
	req, err := http.NewRequestWithContext(ctx, method, "https://burrow"+path+"?"+q.Encode(), body)
	if err != nil {
		return err
	}
	resp, err := c.do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil || out == nil {
		return err
	}
	return json.Unmarshal(b, out)
}

const quickCall = 20 * time.Second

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
	ctx, cancel := context.WithTimeout(ctx, quickCall)
	defer cancel()
	var out []Entry
	err := n.client(peerID).call(ctx, "/v1/list", url.Values{"share": {share}, "path": {path}}, nil, &out)
	return out, err
}

func (n *Node) Mkdir(ctx context.Context, peerID, share, dir, name string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, quickCall)
	defer cancel()
	var out nameMsg
	err := n.client(peerID).call(ctx, "/v1/mkdir", url.Values{"share": {share}, "path": {dir}, "name": {name}}, struct{}{}, &out)
	return out.Name, err
}

func (n *Node) Delete(peerID, share, path string) error {
	ctx, cancel := context.WithTimeout(n.ctx, quickCall)
	defer cancel()
	return n.client(peerID).call(ctx, "/v1/delete", url.Values{"share": {share}, "path": {path}}, struct{}{}, nil)
}
