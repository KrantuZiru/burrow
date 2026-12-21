package core

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"sync"
	"sync/atomic"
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
	Sized       bool // Total is final; a folder has to be looked through first
	Files       int
	Started     time.Time
	Ended       time.Time
	SavedAs     string // local path of a finished download
}

type job struct {
	mu     sync.Mutex
	n      *Node
	start  chan struct{} // closed when it is this job's turn
	turn   bool          // guarded by transfers.mu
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
	mu      sync.Mutex
	next    int
	jobs    []*job
	running int
	moved   atomic.Int64
}

const maxRunning = 2

// Moved counts every byte sent or received so far, for working out the speed.
func (n *Node) Moved() int64 { return n.xfer.moved.Load() }

// pump starts waiting jobs in name order. Call it with xfer.mu held.
func (x *transfers) pump() {
	for x.running < maxRunning {
		var next *job
		for _, j := range x.jobs {
			j.mu.Lock()
			waiting := j.t.State == Queued && !j.turn && j.ctx.Err() == nil
			j.mu.Unlock()
			if waiting && (next == nil || lessFold(j.t.Name, next.t.Name)) {
				next = j
			}
		}
		if next == nil {
			return
		}
		next.turn = true
		x.running++
		close(next.start)
	}
}

// Transfers lists everything, sorted by name.
func (n *Node) Transfers() []Transfer {
	n.xfer.mu.Lock()
	defer n.xfer.mu.Unlock()
	out := make([]Transfer, 0, len(n.xfer.jobs))
	for _, j := range n.xfer.jobs {
		j.mu.Lock()
		out = append(out, j.t)
		j.mu.Unlock()
	}
	sort.SliceStable(out, func(i, j int) bool { return lessFold(out[i].Name, out[j].Name) })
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

// startQueue is separate from enqueue so that a whole batch is in, and can be
// taken in name order, before anything starts.
func (n *Node) startQueue() {
	n.xfer.mu.Lock()
	defer n.xfer.mu.Unlock()
	n.xfer.pump()
}

// enqueue adds a job. size is -1 if it isn't known yet.
func (n *Node) enqueue(peerID, name string, upload bool, size int64, run func(j *job) error) {
	j := n.newJob(peerID, name, upload, size)
	n.add(j)
	go n.work(j, run)
}

func (n *Node) newJob(peerID, name string, upload bool, size int64) *job {
	ctx, cancel := context.WithCancel(n.ctx)
	j := &job{n: n, start: make(chan struct{}), ctx: ctx, cancel: cancel}
	j.t = Transfer{Name: name, Peer: n.peerName(peerID), Upload: upload, State: Queued, Total: max(size, 0), Sized: size >= 0}
	return j
}

func (n *Node) add(j *job) {
	n.xfer.mu.Lock()
	n.xfer.next++
	j.edit(func(t *Transfer) { t.ID = n.xfer.next })
	n.xfer.jobs = append(n.xfer.jobs, j)
	n.xfer.mu.Unlock()
	n.changed()
}

func (n *Node) work(j *job, run func(j *job) error) {
	ctx := j.ctx
	defer j.cancel()
	var err error
	select {
	case <-j.start:
		j.edit(func(t *Transfer) { t.State = Running; t.Started = time.Now() })
		n.changed()
		err = run(j)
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
	n.xfer.mu.Lock()
	if j.turn { // it may have been cancelled just as its turn came
		n.xfer.running--
	}
	n.xfer.pump()
	n.xfer.mu.Unlock()
	if f := j.t; f.State == Failed { // nothing changes it after this
		n.logf("transfer of %q failed: %s", f.Name, f.Err)
		if n.OnTransferFailed != nil {
			n.OnTransferFailed()
		}
	}
	n.changed()
}

// files copies the files of a folder. Small ones go several at once, because
// most of their time is spent waiting for the network and the disks.
type files struct {
	wg    sync.WaitGroup
	slots chan struct{}
	mu    sync.Mutex
	err   error
}

const (
	filesAtOnce = 8
	smallFile   = 4 << 20
	tinyFile    = 64 << 10 // cheaper to send than to ask first
)

func newFiles() *files { return &files{slots: make(chan struct{}, filesAtOnce)} }

func (f *files) stopped() error { f.mu.Lock(); defer f.mu.Unlock(); return f.err }

// copy runs do, now or in the background. An error from it stops the rest.
func (f *files) copy(size int64, do func() error) error {
	if size > smallFile {
		f.wg.Wait()
	}
	f.slots <- struct{}{}
	if err := f.stopped(); err != nil {
		<-f.slots
		return err
	}
	run := func() {
		defer func() { <-f.slots }()
		if err := do(); err != nil {
			f.mu.Lock()
			if f.err == nil {
				f.err = err
			}
			f.mu.Unlock()
		}
	}
	if size > smallFile {
		run()
		return f.stopped()
	}
	f.wg.Go(run)
	return nil
}

func (f *files) wait() error { f.wg.Wait(); return f.stopped() }

// watched is a file being sent. It counts progress, and cancels the transfer
// if it stalls.
type watched struct {
	r     io.Reader
	j     *job
	timer *time.Timer
	h     hash.Hash
	atEOF func(sum string)
	mu    sync.Mutex
	n     int64
	void  bool
}

func (w *watched) Read(b []byte) (int, error) {
	c, err := w.r.Read(b)
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.void {
		return 0, net.ErrClosed
	}
	w.timer.Reset(stallTimeout)
	w.n += int64(c)
	w.j.edit(func(t *Transfer) { t.Done += int64(c) })
	w.j.n.xfer.moved.Add(int64(c))
	w.h.Write(b[:c])
	if err == io.EOF {
		w.atEOF(hex.EncodeToString(w.h.Sum(nil)))
	}
	return c, err
}

// undo takes back the progress of an attempt that failed. The connection may
// still be reading in the background, which must not count any more.
func (w *watched) undo() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.void = true
	w.timer.Stop()
	w.j.edit(func(t *Transfer) { t.Done -= w.n })
}

var errStalled = errors.New("the connection stalled")

func stallGuard(ctx context.Context) (context.Context, *time.Timer, func()) {
	ctx, cancel := context.WithCancelCause(ctx)
	t := time.AfterFunc(stallTimeout, func() { cancel(errStalled) })
	return ctx, t, func() { t.Stop(); cancel(nil) }
}

var retryWaits = []time.Duration{time.Second, 4 * time.Second, 10 * time.Second}

// retry repeats something that failed because of the connection. A clear answer
// from the other device, or a problem with a local file, isn't retried.
func retry(j *job, do func(again bool) error) error {
	for i := 0; ; i++ {
		err := do(i > 0)
		if err == nil || i == len(retryWaits) || j.ctx.Err() != nil || !retryable(err) {
			return err
		}
		j.n.logf("trying again: %v", err)
		select {
		case <-time.After(retryWaits[i]):
		case <-j.ctx.Done():
			return j.ctx.Err()
		}
	}
}

func retryable(err error) bool {
	var ae *apiError
	var pe *os.PathError
	var gu gaveUp
	return !errors.As(err, &gu) && !errors.As(err, &ae) && !errors.As(err, &pe) && !errors.Is(err, ErrWrongDevice) && !errors.Is(err, errChanged)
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
		size := it.Size
		if it.Dir {
			size = -1
		}
		n.enqueue(peerID, it.Name, false, size, func(j *job) error { return n.download(j, peerID, share, dir, it) })
	}
	n.startQueue()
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
		name, err := n.fetch(j, peerID, share, from, root, ".", top)
		if err == nil {
			j.edit(func(t *Transfer) { t.Files = 1; t.SavedAs = filepath.Join(dest, name) })
		}
		return err
	}

	tree, err := n.walk(j, peerID, share, from)
	if err != nil {
		return err
	}
	j.edit(func(t *Transfer) { t.Sized = true })
	all := newFiles()
	defer all.wg.Wait() // before the folder is closed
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
			err := all.copy(e.Size, func() error {
				if _, err := n.fetch(j, peerID, share, path.Join(f.remote, e.Name), root, f.local, e); err != nil {
					if fatal(j, err) {
						return err
					}
					j.fail(e.Name, err)
					return nil
				}
				j.edit(func(t *Transfer) { t.Files++ })
				return nil
			})
			if err != nil {
				return err
			}
		}
	}
	return all.wait()
}

// folder is one folder of a remote tree, in an order where parents come first.
type folder struct {
	remote  string
	parent  int // index, or -1 for the top
	entries []Entry
	local   string
}

// walk lists a whole tree first, so that the progress bar is honest. The other
// device's names are only ever sent back to it; local names are made fresh.
func (n *Node) walk(j *job, peerID, share, from string) ([]folder, error) {
	tree := []folder{{remote: from, parent: -1}}
	for i := 0; i < len(tree); i++ {
		var list []Entry
		err := retry(j, func(bool) (err error) {
			list, err = n.list(j.ctx, slowCall, peerID, share, tree[i].remote)
			return err
		})
		if err != nil {
			if i == 0 || fatal(j, err) {
				return nil, err
			}
			j.fail(path.Base(tree[i].remote), err)
			continue
		}
		depth := 0
		for p := i; p >= 0; p = tree[p].parent {
			depth++
		}
		if depth > maxDepth || len(tree) > 200_000 {
			return nil, errors.New("that folder is nested too deeply or has too many subfolders")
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
	return tree, nil
}

func (n *Node) fetch(j *job, peerID, share, from string, root *os.Root, dir string, e Entry) (name string, err error) {
	err = retry(j, func(bool) error {
		r := &remoteFile{n: n, j: j, peerID: peerID, share: share, from: from}
		defer r.close()
		err := r.open(0)
		if err != nil {
			return err
		}
		if r.size != e.Size { // it changed since it was listed
			j.edit(func(t *Transfer) { t.Total += r.size - e.Size })
			e.Size = r.size
		}
		name, err = receive(root, dir, e.Name, r, r.size, e.ModTime, r.intact)
		if err != nil {
			j.edit(func(t *Transfer) { t.Done -= r.pos })
		}
		return err
	})
	return name, err
}

// remoteFile reads a file from another device. If the connection drops it
// carries on from the same place, as long as the file hasn't changed.
type remoteFile struct {
	n                   *Node
	j                   *job
	peerID, share, from string

	size  int64
	mod   string
	resp  *http.Response
	ctx   context.Context
	timer *time.Timer
	stop  func()
	pos   int64
	tail  hash.Hash // of what came after the last interruption, if there was one
	tries int
}

// errStartOver means that carrying on isn't possible, but starting again is.
var errStartOver = errors.New("the file changed while it was being copied")

// gaveUp is a connection problem that has been retried enough already.
type gaveUp struct{ error }

func (g gaveUp) Unwrap() error { return g.error }

func (r *remoteFile) close() {
	if r.resp != nil {
		r.stop()
		r.resp.Body.Close()
		r.resp = nil
	}
}

func (r *remoteFile) open(off int64) error {
	r.close()
	ctx, timer, stop := stallGuard(r.j.ctx)
	q := url.Values{"share": {r.share}, "path": {r.from}}
	if off > 0 {
		q.Set("offset", strconv.FormatInt(off, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://bunshare/v1/file?"+q.Encode(), nil)
	if err != nil {
		stop()
		return err
	}
	resp, err := r.n.client(r.peerID).do(req)
	if err != nil {
		err = causeOf(ctx, err)
		stop()
		return err
	}
	r.resp, r.ctx, r.timer, r.stop = resp, ctx, timer, stop
	size, err := strconv.ParseInt(resp.Header.Get("X-Size"), 10, 64)
	if err != nil || size < 0 {
		return errCorrupt
	}
	mod := resp.Header.Get("X-Modified")
	if off == 0 {
		r.size, r.mod = size, mod
		return nil
	}
	if size != r.size || mod != r.mod || resp.Header.Get("X-Offset") != strconv.FormatInt(off, 10) {
		return errStartOver
	}
	r.tail = sha256.New()
	return nil
}

func (r *remoteFile) Read(b []byte) (int, error) {
	for {
		var c int
		err := net.ErrClosed
		if r.resp != nil {
			c, err = r.resp.Body.Read(b)
			r.timer.Reset(stallTimeout)
		}
		if c > 0 {
			r.pos += int64(c)
			r.tries = 0
			r.j.edit(func(t *Transfer) { t.Done += int64(c) })
			r.n.xfer.moved.Add(int64(c))
			if r.tail != nil {
				r.tail.Write(b[:c])
			}
			if err != io.EOF {
				err = nil // a problem shows up again on the next read
			}
		}
		if c > 0 || err == nil || err == io.EOF {
			return c, err
		}
		if r.resp != nil {
			err = causeOf(r.ctx, err)
		}
		if r.pos == 0 || r.j.ctx.Err() != nil {
			return 0, err
		}
		for {
			if r.tries == len(retryWaits) {
				return 0, gaveUp{err}
			}
			r.n.logf("carrying on with %q: %v", r.from, err)
			select {
			case <-time.After(retryWaits[r.tries]):
			case <-r.j.ctx.Done():
				return 0, r.j.ctx.Err()
			}
			r.tries++
			if err = r.open(r.pos); err == nil {
				break
			}
			if r.close(); !retryable(err) || err == errStartOver {
				return 0, err
			}
		}
	}
}

// intact compares the checksum that follows the contents. After an interruption
// it only covers the rest, and the encryption already vouched for what came before.
func (r *remoteFile) intact(whole hash.Hash) bool {
	if r.resp == nil {
		return false
	}
	if r.tail != nil {
		whole = r.tail
	}
	return sumMatches(whole, r.resp.Trailer.Get("X-Sha256"))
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
		size := int64(-1)
		if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
			size = fi.Size()
		}
		n.enqueue(peerID, filepath.Base(p), true, size, func(j *job) error { return n.upload(j, peerID, share, dir, p) })
	}
	n.startQueue()
}

// UploadStream sends something that isn't an ordinary file, such as a document
// picked on Android.
func (n *Node) UploadStream(peerID, share, dir, name string, open func() (io.ReadCloser, error)) {
	n.enqueue(peerID, name, true, -1, func(j *job) error {
		src, err := open()
		if err != nil {
			return err
		}
		defer src.Close()
		if err := n.send(j, peerID, share, dir, name, src, -1, time.Time{}); err != nil {
			return err
		}
		j.edit(func(t *Transfer) { t.Files = 1; t.Total = t.Done; t.Sized = true })
		return nil
	})
	n.startQueue()
}

func (n *Node) upload(j *job, peerID, share, dir, local string) error {
	local = filepath.Clean(local) // the walk below compares paths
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
	j.edit(func(t *Transfer) { t.Total = total; t.Sized = true })
	remote := map[string]string{}
	all := newFiles()
	err = filepath.WalkDir(local, func(p string, d os.DirEntry, err error) error {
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
			// Only the top folder must be new. The ones inside it are ours.
			var name string
			err := retry(j, func(bool) (err error) {
				name, err = n.mkdir(j.ctx, slowCall, peerID, share, to, filepath.Base(p), p != local)
				return err
			})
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
		size := int64(0)
		if fi, err := d.Info(); err == nil {
			size = fi.Size()
		}
		return all.copy(size, func() error {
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
	})
	if werr := all.wait(); err == nil {
		err = werr
	}
	return err
}

func (n *Node) sendPath(j *job, peerID, share, dir, local, name string) error {
	return retry(j, func(again bool) error {
		if again && n.arrived(j, peerID, share, dir, local, name) {
			return nil
		}
		return n.sendOnce(j, peerID, share, dir, local, name)
	})
}

// arrived checks whether an upload made it although its answer got lost, so
// that trying again doesn't leave a second copy.
func (n *Node) arrived(j *job, peerID, share, dir, local, name string) bool {
	fi, err := os.Stat(local)
	if err != nil {
		return false
	}
	list, err := n.list(j.ctx, slowCall, peerID, share, dir)
	if err != nil {
		return false
	}
	for _, e := range list {
		if !e.Dir && e.Name == portableName(name) && e.Size == fi.Size() && e.ModTime.UnixMilli() == fi.ModTime().UnixMilli() {
			j.edit(func(t *Transfer) { t.Done += e.Size })
			return true
		}
	}
	return false
}

func (n *Node) sendOnce(j *job, peerID, share, dir, local, name string) error {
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
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, "https://bunshare/v1/file?"+q.Encode(), io.NopCloser(body))
	if err != nil {
		return err
	}
	req.ContentLength = -1 // trailers need a chunked body
	req.Trailer = trailer
	// Wait for a go-ahead, so a refusal costs one round trip and not the file.
	if size < 0 || size > tinyFile {
		req.Header.Set("Expect", "100-continue")
	}
	resp, err := n.client(peerID).do(req)
	if err != nil {
		body.undo()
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
