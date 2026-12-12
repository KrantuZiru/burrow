package core

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"
)

// Pairing is Bluetooth-style numeric comparison:
//
//	asker -> answerer  start
//	asker <- answerer  commitment to a random nonce Nb
//	asker -> answerer  random nonce Na
//	asker <- answerer  Nb, checked against the commitment
//
// Both then show a code made from both keys and both nonces. Someone in the
// middle has to fix their own nonces before learning the real ones, so they
// can't search for a pair of matching codes: they get a one-in-a-million guess
// per attempt, and only while the user has pairing switched on.

const (
	pairWindow   = 5 * time.Minute
	pairDecision = 2 * time.Minute
	pairAttempts = 5
	nonceSize    = 32
)

func hashParts(parts ...[]byte) []byte {
	h := sha256.New()
	for _, p := range parts {
		binary.Write(h, binary.BigEndian, uint32(len(p)))
		h.Write(p)
	}
	return h.Sum(nil)
}

func pairCommit(askerID, answererID string, nb []byte) []byte {
	return hashParts([]byte("burrow pair commit v1"), []byte(askerID), []byte(answererID), nb)
}

func pairCode(askerID, answererID string, na, nb []byte) string {
	sum := hashParts([]byte("burrow pair code v1"), []byte(askerID), []byte(answererID), na, nb)
	n := binary.BigEndian.Uint64(sum) % 1_000_000
	return fmt.Sprintf("%03d %03d", n/1000, n%1000)
}

func newNonce() []byte {
	b := make([]byte, nonceSize)
	rand.Read(b)
	return b
}

// PairRequest is an incoming request waiting for the user to compare codes.
type PairRequest struct {
	ID, Name, Code string
	s              *pairSession
}

func (r *PairRequest) Answer(ok bool) {
	select {
	case r.s.decision <- ok:
	default:
	}
}

// Done is closed when the attempt is over, however it ended.
func (r *PairRequest) Done() <-chan struct{} { return r.s.done }

// Paired reports the outcome once Done is closed.
func (r *PairRequest) Paired() bool { return r.s.paired }

type pairSession struct {
	peerID, name, addr string
	nb                 []byte
	revealed           bool
	confirming         bool
	paired             bool
	decision           chan bool
	done               chan struct{}
	timer              *time.Timer
}

type pairing struct {
	mu        sync.Mutex
	openUntil time.Time
	attempts  int
	cur       *pairSession
}

// OpenPairing lets other devices ask to pair for a few minutes. Outside that
// time requests are refused without bothering the user.
func (n *Node) OpenPairing() time.Time {
	n.pair.mu.Lock()
	defer n.pair.mu.Unlock()
	n.pair.openUntil = time.Now().Add(pairWindow)
	n.pair.attempts = 0
	return n.pair.openUntil
}

func (n *Node) ClosePairing() {
	n.pair.mu.Lock()
	n.pair.openUntil = time.Time{}
	s := n.pair.cur
	n.pair.mu.Unlock()
	if s != nil {
		n.endPair(s, false)
	}
}

func (n *Node) PairingOpen() bool {
	n.pair.mu.Lock()
	defer n.pair.mu.Unlock()
	return time.Now().Before(n.pair.openUntil)
}

func (n *Node) endPair(s *pairSession, paired bool) {
	n.pair.mu.Lock()
	defer n.pair.mu.Unlock()
	if n.pair.cur != s {
		return
	}
	n.pair.cur = nil
	s.paired = paired
	s.timer.Stop()
	if paired {
		n.pair.openUntil = time.Time{}
	}
	close(s.done)
}

type pairStartMsg struct {
	Name string `json:"name"`
	Port int    `json:"port"`
}
type pairStartReply struct {
	Name   string `json:"name"`
	Commit string `json:"commit"`
}
type pairNonceMsg struct {
	Nonce string `json:"nonce"`
}

func (n *Node) handlePairStart(w http.ResponseWriter, r *http.Request, peerID string) {
	var m pairStartMsg
	if !readJSON(w, r, &m) {
		return
	}
	n.pair.mu.Lock()
	defer n.pair.mu.Unlock()
	if !time.Now().Before(n.pair.openUntil) {
		httpError(w, http.StatusForbidden, "that device isn't accepting pairing right now. On it, click \"Allow pairing\" and try again")
		return
	}
	if n.pair.cur != nil {
		httpError(w, http.StatusConflict, "that device is already pairing with something. Try again in a moment")
		return
	}
	if n.pair.attempts >= pairAttempts {
		n.pair.openUntil = time.Time{}
		httpError(w, http.StatusForbidden, "too many pairing attempts. On that device, click \"Allow pairing\" again")
		return
	}
	n.pair.attempts++
	s := &pairSession{
		peerID: peerID, name: cleanName(m.Name), addr: hostPort(r.RemoteAddr, m.Port),
		nb: newNonce(), decision: make(chan bool, 1), done: make(chan struct{}),
	}
	s.timer = time.AfterFunc(15*time.Second, func() { n.endPair(s, false) })
	n.pair.cur = s
	writeJSON(w, pairStartReply{
		Name:   n.store.Get().Name,
		Commit: hex.EncodeToString(pairCommit(peerID, n.ident.ID, s.nb)),
	})
}

func (n *Node) handlePairNonce(w http.ResponseWriter, r *http.Request, peerID string) {
	var m pairNonceMsg
	if !readJSON(w, r, &m) {
		return
	}
	na, err := hex.DecodeString(m.Nonce)
	if err != nil || len(na) != nonceSize {
		httpError(w, http.StatusBadRequest, "bad request")
		return
	}
	n.pair.mu.Lock()
	s := n.pair.cur
	// revealed makes this one-shot: a second nonce could steer the code.
	if s == nil || s.peerID != peerID || s.revealed {
		n.pair.mu.Unlock()
		httpError(w, http.StatusConflict, "this pairing attempt has expired")
		return
	}
	s.revealed = true
	s.timer.Reset(pairDecision)
	req := &PairRequest{ID: peerID, Name: s.name, Code: pairCode(peerID, n.ident.ID, na, s.nb), s: s}
	n.pair.mu.Unlock()
	writeJSON(w, pairNonceMsg{Nonce: hex.EncodeToString(s.nb)})
	if n.OnPairRequest != nil {
		n.OnPairRequest(req)
	}
}

// handlePairConfirm is sent once the asking user accepted the code. It waits
// for the user here, and only a yes on both sides stores anything.
func (n *Node) handlePairConfirm(w http.ResponseWriter, r *http.Request, peerID string) {
	n.pair.mu.Lock()
	s := n.pair.cur
	if s == nil || s.peerID != peerID || !s.revealed || s.confirming {
		n.pair.mu.Unlock()
		httpError(w, http.StatusConflict, "this pairing attempt has expired")
		return
	}
	s.confirming = true
	n.pair.mu.Unlock()

	ok := false
	select {
	case ok = <-s.decision:
	case <-s.done:
	case <-r.Context().Done():
	}
	if !ok {
		n.endPair(s, false)
		httpError(w, http.StatusForbidden, "pairing was declined on the other device")
		return
	}
	if err := n.addPeer(peerID, s.name, s.addr); err != nil {
		n.endPair(s, false)
		httpError(w, http.StatusInternalServerError, "the other device couldn't save the pairing")
		return
	}
	n.endPair(s, true)
	writeJSON(w, struct{}{})
}

func (n *Node) handlePairCancel(w http.ResponseWriter, r *http.Request, peerID string) {
	n.pair.mu.Lock()
	s := n.pair.cur
	n.pair.mu.Unlock()
	if s != nil && s.peerID == peerID {
		n.endPair(s, false)
	}
	writeJSON(w, struct{}{})
}

// Outgoing is a pairing this device asked for, with the code to compare.
type Outgoing struct {
	ID, Name, Code string
	n              *Node
	c              *peerClient
}

// StartPair asks a device to pair. id may be empty when only its address is
// known.
func (n *Node) StartPair(ctx context.Context, id string, addrs []string) (*Outgoing, error) {
	if id == n.ident.ID {
		return nil, errors.New("that's this device")
	}
	c := n.newClient(id, func() []string { return addrs })
	var sr pairStartReply
	cfg := n.store.Get()
	if err := c.call(ctx, "/pair/start", nil, pairStartMsg{Name: cfg.Name, Port: n.Port()}, &sr); err != nil {
		c.close()
		return nil, err
	}
	fail := func(err error) (*Outgoing, error) {
		c.call(ctx, "/pair/cancel", nil, struct{}{}, nil)
		c.close()
		return nil, err
	}
	peerID := c.peerID()
	if peerID == n.ident.ID {
		return fail(errors.New("that's this device"))
	}
	na := newNonce()
	var nr pairNonceMsg
	if err := c.call(ctx, "/pair/nonce", nil, pairNonceMsg{Nonce: hex.EncodeToString(na)}, &nr); err != nil {
		return fail(err)
	}
	nb, err1 := hex.DecodeString(nr.Nonce)
	commit, err2 := hex.DecodeString(sr.Commit)
	if err1 != nil || err2 != nil || len(nb) != nonceSize ||
		subtle.ConstantTimeCompare(commit, pairCommit(n.ident.ID, peerID, nb)) != 1 {
		return fail(errors.New("the other device broke the pairing rules. Someone may be interfering, so pairing was stopped"))
	}
	return &Outgoing{ID: peerID, Name: cleanName(sr.Name), Code: pairCode(n.ident.ID, peerID, na, nb), n: n, c: c}, nil
}

// Confirm is called after the user accepted the code, and returns once the
// other side has too.
func (o *Outgoing) Confirm(ctx context.Context) error {
	defer o.c.close()
	ctx, cancel := context.WithTimeout(ctx, pairDecision+10*time.Second)
	defer cancel()
	if err := o.c.call(ctx, "/pair/confirm", nil, struct{}{}, nil); err != nil {
		return err
	}
	return o.n.addPeer(o.ID, o.Name, o.c.lastAddr())
}

func (o *Outgoing) Cancel() {
	defer o.c.close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	o.c.call(ctx, "/pair/cancel", nil, struct{}{}, nil)
}
