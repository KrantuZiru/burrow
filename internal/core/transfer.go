package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"time"
)

type State string

const (
	Queued    State = "waiting"
	Running   State = "running"
	Finished  State = "done"
	Failed    State = "failed"
	Cancelled State = "cancelled"
)

// Transfer is a snapshot of one queued item, which may be a whole folder.
type Transfer struct {
	ID          int
	Name, Peer  string
	Upload      bool
	State       State
	Err         string
	Done, Total int64
	Files       int
	Started     time.Time
	Ended       time.Time
	SavedAs     string // local path of a finished download
}

type job struct {
	mu     sync.Mutex
	t      Transfer
	failed int
	first  error
	ctx    context.Context
	cancel context.CancelFunc
}

func (j *job) edit(f func(t *Transfer)) { j.mu.Lock(); f(&j.t); j.mu.Unlock() }

// fail notes one bad file without giving up on the rest of the folder.
func (j *job) fail(name string, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.failed++
	if j.first == nil {
		j.first = fmt.Errorf("%s: %w", name, err)
	}
}

type transfers struct {
	mu   sync.Mutex
	next int
	jobs []*job
	slot chan struct{}
}

func (n *Node) Transfers() []Transfer {
	n.xfer.mu.Lock()
	defer n.xfer.mu.Unlock()
	out := make([]Transfer, 0, len(n.xfer.jobs))
	for i := len(n.xfer.jobs) - 1; i >= 0; i-- {
		j := n.xfer.jobs[i]
		j.mu.Lock()
		out = append(out, j.t)
		j.mu.Unlock()
	}
	return out
}

func (n *Node) CancelTransfer(id int) {
	n.xfer.mu.Lock()
	defer n.xfer.mu.Unlock()
	for _, j := range n.xfer.jobs {
		if j.t.ID == id {
			j.cancel()
		}
	}
}

// ClearTransfers forgets everything that is no longer running.
func (n *Node) ClearTransfers() {
	n.xfer.mu.Lock()
	var keep []*job
	for _, j := range n.xfer.jobs {
		j.mu.Lock()
		if j.t.State == Queued || j.t.State == Running {
			keep = append(keep, j)
		}
		j.mu.Unlock()
	}
	n.xfer.jobs = keep
	n.xfer.mu.Unlock()
	n.changed()
}

func (n *Node) enqueue(peerID, name string, upload bool, run func(j *job) error) int {
	ctx, cancel := context.WithCancel(n.ctx)
	j := &job{ctx: ctx, cancel: cancel}
	n.xfer.mu.Lock()
	n.xfer.next++
	j.t = Transfer{ID: n.xfer.next, Name: name, Peer: n.peerName(peerID), Upload: upload, State: Queued}
	id := j.t.ID
	n.xfer.jobs = append(n.xfer.jobs, j)
	n.xfer.mu.Unlock()
	n.changed()
	go func() {
		defer cancel()
		var err error
		select {
		case n.xfer.slot <- struct{}{}:
			j.edit(func(t *Transfer) { t.State = Running; t.Started = time.Now() })
			n.changed()
			err = run(j)
			<-n.xfer.slot
		case <-ctx.Done():
			err = ctx.Err()
		}
		j.edit(func(t *Transfer) {
			t.Ended = time.Now()
			switch {
			case err != nil && ctx.Err() != nil:
				t.State = Cancelled
			case err != nil:
				t.State, t.Err = Failed, err.Error()
			case j.failed > 0:
				t.State = Failed
				t.Err = fmt.Sprintf("%d of %d files didn't transfer. First problem: %v", j.failed, j.failed+t.Files, j.first)
			default:
				t.State = Finished
			}
		})
		n.changed()
	}()
	return id
}

// watched counts progress, and cancels the transfer if it stalls.
type watched struct {
	r     io.Reader
	j     *job
	timer *time.Timer
	h     hash.Hash
	atEOF func(sum string)
}

func (w *watched) Read(b []byte) (int, error) {
	c, err := w.r.Read(b)
	w.timer.Reset(stallTimeout)
	if c > 0 {
		w.j.edit(func(t *Transfer) { t.Done += int64(c) })
		if w.h != nil {
			w.h.Write(b[:c])
		}
	}
	if err == io.EOF && w.atEOF != nil {
		w.atEOF(hex.EncodeToString(w.h.Sum(nil)))
	}
	return c, err
}

var errStalled = errors.New("the connection stalled")

func stallGuard(ctx context.Context) (context.Context, *time.Timer, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	t := time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	return ctx, t, func() { t.Stop(); cancel(nil) }
}

// fatal reports whether carrying on with the remaining files is pointless.
func fatal(j *job, err error) bool {
	if j.ctx.Err() != nil {
		return true
	}
	var ae *apiError
	if errors.As(err, &ae) {
		return ae.code == http.StatusServiceUnavailable || ae.msg == "not paired"
	}
	var pe *os.PathError
	return !errors.Is(err, errCorrupt) && !errors.As(err, &pe)
}

// Download fetches files or folders into the download folder, one queued
// transfer per item.
func (n *Node) Download(peerID, share, dir string, items []Entry) {
	for _, it := range items {
		n.enqueue(peerID, it.Name, false, func(j *job) error { return n.download(j, peerID, share, dir, it) })
	}
}

func (n *Node) download(j *job, peerID, share, dir string, top Entry) error {
	dest := n.store.Get().DownloadDir
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(dest)
	if err != nil {
		return err
	}
	defer root.Close()
	from := path.Join(dir, top.Name)
	if !top.Dir {
		j.edit(func(t *Transfer) { t.Total = top.Size })
		name, err := n.fetch(j, peerID, share, from, root, ".", top)
		if err == nil {
			j.edit(func(t *Transfer) { t.Files = 1; t.SavedAs = filepath.Join(dest, name) })
		}
		return err
	}

	// List the whole tree first so the progress bar is honest. The other
	// device's names are only ever sent back to it; local names are made fresh.
	type folder struct {
		remote  string
		parent  int
		entries []Entry
		local   string
	}
	tree := []folder{{remote: from, parent: -1}}
	for i := 0; i < len(tree); i++ {
		list, err := n.List(j.ctx, peerID, share, tree[i].remote)
		if err != nil {
			if i == 0 || fatal(j, err) {
				return err
			}
			j.fail(path.Base(tree[i].remote), err)
			continue
		}
		depth := 0
		for p := i; p >= 0; p = tree[p].parent {
			depth++
		}
		if depth > maxDepth || len(tree) > 200_000 {
			return errors.New("that folder is nested too deeply or has too many subfolders")
		}
		tree[i].entries = list
		for _, e := range list {
			if e.Dir {
				tree = append(tree, folder{remote: path.Join(tree[i].remote, e.Name), parent: i})
			} else {
				j.edit(func(t *Transfer) { t.Total += max(e.Size, 0) })
			}
		}
	}
	for i := range tree {
		f := &tree[i]
		parent := "."
		if f.parent >= 0 {
			parent = tree[f.parent].local
		}
		name, err := mkdirUnique(root, parent, path.Base(f.remote))
		if err != nil {
			return err
		}
		f.local = filepath.Join(parent, name)
		if i == 0 {
			j.edit(func(t *Transfer) { t.SavedAs = filepath.Join(dest, name) })
		}
		for _, e := range f.entries {
			if e.Dir {
				continue
			}
			if _, err := n.fetch(j, peerID, share, path.Join(f.remote, e.Name), root, f.local, e); err != nil {
				if fatal(j, err) {
					return err
				}
				j.fail(e.Name, err)
				continue
			}
			j.edit(func(t *Transfer) { t.Files++ })
		}
	}
	return nil
}

func (n *Node) fetch(j *job, peerID, share, from string, root *os.Root, dir string, e Entry) (string, error) {
	ctx, timer, stop := stallGuard(j.ctx)
	defer stop()
	q := url.Values{"share": {share}, "path": {from}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://burrow/v1/file?"+q.Encode(), nil)
	if err != nil {
		return "", err
	}
	resp, err := n.client(peerID).do(req)
	if err != nil {
		return "", causeOf(ctx, err)
	}
	defer resp.Body.Close()
	size, err := strconv.ParseInt(resp.Header.Get("X-Size"), 10, 64)
	if err != nil || size < 0 {
		return "", errCorrupt
	}
	if size != e.Size { // it changed since it was listed
		j.edit(func(t *Transfer) { t.Total += size - e.Size })
	}
	name, err := receive(root, dir, e.Name, &watched{r: resp.Body, j: j, timer: timer}, size, e.ModTime,
		func() string { return resp.Trailer.Get("X-Sha256") })
	return name, causeOf(ctx, err)
}

func causeOf(ctx context.Context, err error) error {
	if err != nil && errors.Is(context.Cause(ctx), errStalled) {
		return errStalled
	}
	return err
}

// Upload sends local files or folders into a folder on another device.
func (n *Node) Upload(peerID, share, dir string, paths []string) {
	for _, p := range paths {
		n.enqueue(peerID, filepath.Base(p), true, func(j *job) error { return n.upload(j, peerID, share, dir, p) })
	}
}

// UploadStream sends something that isn't an ordinary file, such as a document
// picked on Android.
func (n *Node) UploadStream(peerID, share, dir, name string, open func() (io.ReadCloser, error)) {
	n.enqueue(peerID, name, true, func(j *job) error {
		src, err := open()
		if err != nil {
			return err
		}
		defer src.Close()
		if err := n.send(j, peerID, share, dir, name, src, -1, time.Time{}); err != nil {
			return err
		}
		j.edit(func(t *Transfer) { t.Files = 1; t.Total = t.Done })
		return nil
	})
}

func (n *Node) upload(j *job, peerID, share, dir, local string) error {
	fi, err := os.Stat(local)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		j.edit(func(t *Transfer) { t.Total = fi.Size() })
		if err := n.sendPath(j, peerID, share, dir, local, fi.Name()); err != nil {
			return err
		}
		j.edit(func(t *Transfer) { t.Files = 1 })
		return nil
	}
	// Links inside a folder are not followed: they could pull in things from
	// outside the folder that was picked.
	var total int64
	filepath.WalkDir(local, func(p string, d os.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if fi, err := d.Info(); err == nil {
				total += fi.Size()
			}
		}
		return j.ctx.Err()
	})
	j.edit(func(t *Transfer) { t.Total = total })
	remote := map[string]string{}
	return filepath.WalkDir(local, func(p string, d os.DirEntry, err error) error {
		if j.ctx.Err() != nil {
			return j.ctx.Err()
		}
		if err != nil {
			j.fail(filepath.Base(p), err)
			return nil
		}
		to := dir
		if p != local {
			to = remote[filepath.Dir(p)]
		}
		if d.IsDir() {
			name, err := n.Mkdir(j.ctx, peerID, share, to, filepath.Base(p))
			if err != nil {
				if p == local || fatal(j, err) {
					return err
				}
				j.fail(d.Name(), err)
				return filepath.SkipDir
			}
			remote[p] = path.Join(to, name)
			return nil
		}
		if !d.Type().IsRegular() {
			j.fail(d.Name(), errors.New("links and special files are skipped"))
			return nil
		}
		if err := n.sendPath(j, peerID, share, to, p, d.Name()); err != nil {
			if fatal(j, err) {
				return err
			}
			j.fail(d.Name(), err)
			return nil
		}
		j.edit(func(t *Transfer) { t.Files++ })
		return nil
	})
}

func (n *Node) sendPath(j *job, peerID, share, dir, local, name string) error {
	f, err := os.Open(local)
	if err != nil {
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return err
	}
	if !fi.Mode().IsRegular() {
		return errors.New("not an ordinary file")
	}
	return n.send(j, peerID, share, dir, name, f, fi.Size(), fi.ModTime())
}

func (n *Node) send(j *job, peerID, share, dir, name string, src io.Reader, size int64, mod time.Time) error {
	ctx, timer, stop := stallGuard(j.ctx)
	defer stop()
	ms := int64(0)
	if !mod.IsZero() {
		ms = mod.UnixMilli()
	}
	q := url.Values{"share": {share}, "path": {dir}, "name": {name},
		"size": {strconv.FormatInt(size, 10)}, "mod": {strconv.FormatInt(ms, 10)}}
	trailer := http.Header{"X-Sha256": nil}
	body := &watched{r: src, j: j, timer: timer, h: sha256.New(), atEOF: func(sum string) { trailer.Set("X-Sha256", sum) }}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "https://burrow/v1/file?"+q.Encode(), io.NopCloser(body))
	if err != nil {
		return err
	}
	req.ContentLength = -1 // trailers need a chunked body
	req.Trailer = trailer
	// Wait for a go-ahead, so a refusal costs one round trip and not the file.
	req.Header.Set("Expect", "100-continue")
	resp, err := n.client(peerID).do(req)
	if err != nil {
		return causeOf(ctx, err)
	}
	resp.Body.Close()
	return nil
}

// SortEntries puts folders first, then sorts by name.
func SortEntries(e []Entry) {
	sort.SliceStable(e, func(i, j int) bool {
		if e[i].Dir != e[j].Dir {
			return e[i].Dir
		}
		return lessFold(e[i].Name, e[j].Name)
	})
}
