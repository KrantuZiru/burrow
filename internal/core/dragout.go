package core

import (
	"context"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

	"crypto/sha256"
)

// maxDragPath is the longest path Windows accepts for a dragged file.
const maxDragPath = 259

var (
	errChanged  = errors.New("the file changed while it was being copied")
	errLongPath = errors.New("the path is too long to drag; use Download instead")
)

// Dragged is remote files and folders being dragged into another program. That
// program asks for the contents when it wants them, so nothing is fetched
// before the drop, and Bunshare never learns where they were put.
type Dragged struct {
	n           *Node
	j           *job
	peer, share string

	ready chan struct{} // closed once files and err are set
	files []*DragFile
	err   error

	show, end sync.Once
	ended     chan struct{}
	ok        bool // set before ended is closed
}

// DragFile is one file or folder. Path is safe to create on this computer and
// comes after the folder it is in.
type DragFile struct {
	Path    string // with forward slashes
	Dir     bool
	Size    int64
	ModTime time.Time

	remote string

	mu   sync.Mutex
	body io.ReadCloser // open at pos, or nil
	trlr func() string
	stop func()
	tick *time.Timer
	h    hash.Hash
	pos  int64
	high int64 // how far it has been read, for the progress bar
	bad  bool  // what was handed out turned out to be wrong
	err  error
}

// DragOut prepares items for dragging. Call End when it is over, dropped or not.
func (n *Node) DragOut(peerID, share, dir string, items []Entry) *Dragged {
	name := "nothing"
	if len(items) > 0 {
		name = items[0].Name
		if len(items) > 1 {
			name += fmt.Sprintf(" and %d more", len(items)-1)
		}
	}
	d := &Dragged{n: n, j: n.newJob(peerID, name, false, -1), peer: peerID, share: share, ready: make(chan struct{}), ended: make(chan struct{})}
	close(d.j.start) // the other program is waiting, so this can't queue
	go func() {
		defer close(d.ready)
		d.files, d.err = d.list(dir, items)
		d.j.edit(func(t *Transfer) { t.Sized = true })
	}()
	return d
}

func (d *Dragged) list(dir string, items []Entry) ([]*DragFile, error) {
	var out []*DragFile
	names := map[string]bool{}
	// add makes up a safe, unused name, because the other device chose this one.
	add := func(parent, remote string, e Entry) string {
		name := portableName(e.Name)
		p := path.Join(parent, name)
		for i := 2; names[strings.ToLower(p)]; i++ {
			ext := path.Ext(name)
			if e.Dir {
				ext = ""
			}
			p = path.Join(parent, fmt.Sprintf("%s (%d)%s", strings.TrimSuffix(name, ext), i, ext))
		}
		names[strings.ToLower(p)] = true
		if len(utf16.Encode([]rune(p))) > maxDragPath {
			d.j.fail(e.Name, errLongPath)
			return p
		}
		out = append(out, &DragFile{Path: p, Dir: e.Dir, Size: max(e.Size, 0), ModTime: e.ModTime, remote: remote})
		return p
	}
	for _, it := range items {
		from := path.Join(dir, it.Name)
		if !it.Dir {
			add("", from, it)
			d.j.edit(func(t *Transfer) { t.Total += max(it.Size, 0) })
			continue
		}
		tree, err := d.n.walk(d.j, d.peer, d.share, from)
		if err != nil {
			return nil, err
		}
		for i := range tree {
			f := &tree[i]
			parent, e := "", it
			if f.parent >= 0 {
				parent, e = tree[f.parent].local, Entry{Name: path.Base(f.remote), Dir: true}
			}
			f.local = add(parent, f.remote, e)
			for _, e := range f.entries {
				if !e.Dir {
					add(f.local, path.Join(f.remote, e.Name), e)
				}
			}
		}
	}
	return out, nil
}

// Files waits until every folder has been looked through.
func (d *Dragged) Files() ([]*DragFile, error) {
	<-d.ready
	return d.files, d.err
}

// Show puts it in the list of transfers. Reading does that too.
func (d *Dragged) Show() {
	d.show.Do(func() {
		d.j.edit(func(t *Transfer) { t.State = Running; t.Started = time.Now() })
		d.n.add(d.j)
		go d.n.work(d.j, d.run)
	})
}

// End says that the other program is finished with it. ok is false if it gave
// up or the drag was cancelled.
func (d *Dragged) End(ok bool) {
	d.end.Do(func() {
		d.ok = ok
		close(d.ended)
		d.show.Do(d.j.cancel) // nobody will see it now, so just stop looking
	})
}

func (d *Dragged) run(j *job) error {
	select {
	case <-d.ready:
	case <-j.ctx.Done():
		return j.ctx.Err()
	}
	if d.err != nil {
		return d.err
	}
	select {
	case <-d.ended:
	case <-j.ctx.Done():
		return j.ctx.Err()
	}
	done, failed := 0, false
	for _, f := range d.files {
		f.mu.Lock()
		f.close()
		switch {
		case f.Dir:
		case f.err != nil:
			j.fail(path.Base(f.Path), f.err)
			failed = true
		case f.high == f.Size:
			done++
		}
		f.mu.Unlock()
	}
	if !d.ok && !failed {
		j.cancel()
		return context.Canceled
	}
	// Files skipped in the other program were the user's choice.
	j.edit(func(t *Transfer) { t.Files = done; t.Total = t.Done })
	return nil
}

// ReadAt fills b from file i, and returns less only at the end of the file. The
// last bytes are held back until the checksum has been compared, so a damaged
// copy always ends in an error. Reading on after a pause or a lost connection
// picks up where it was.
func (d *Dragged) ReadAt(i int, b []byte, off int64) (int, error) {
	files, err := d.Files()
	if err != nil {
		return 0, err
	}
	if i < 0 || i >= len(files) || files[i].Dir || off < 0 {
		return 0, errBadPath
	}
	d.Show()
	f := files[i]
	f.mu.Lock()
	defer f.mu.Unlock()
	if off >= f.Size {
		return 0, io.EOF
	}
	b = b[:min(int64(len(b)), f.Size-off)]
	n, tries := 0, 0
	for n < len(b) {
		c, err := d.step(f, b[n:], off+int64(n))
		if c > 0 {
			n, tries = n+c, 0
			fresh := max(off+int64(n)-f.high, 0)
			f.high += fresh
			d.j.edit(func(t *Transfer) { t.Done += fresh })
			d.n.xfer.moved.Add(int64(c))
		}
		if err == nil {
			continue
		}
		f.close()
		if d.j.ctx.Err() != nil {
			return n, d.j.ctx.Err()
		}
		if !retryable(err) || f.bad || tries == len(retryWaits) {
			d.n.logf("dragging out %q: %v", f.Path, err)
			f.err = err
			return n, err
		}
		select {
		case <-time.After(retryWaits[tries]):
		case <-d.j.ctx.Done():
			return n, d.j.ctx.Err()
		}
		tries++
	}
	f.err = nil
	return n, nil
}

func (d *Dragged) step(f *DragFile, b []byte, off int64) (int, error) {
	if f.bad && off > 0 { // only starting over can fix it
		return 0, errCorrupt
	}
	if f.body == nil || f.pos != off {
		f.close()
		if err := d.open(f, off); err != nil {
			return 0, err
		}
	}
	c, err := f.body.Read(b)
	f.tick.Reset(stallTimeout)
	f.h.Write(b[:c])
	f.pos += int64(c)
	if f.pos < f.Size {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return c, err
	}
	// All of it is here. The checksum follows the contents.
	if err == nil {
		_, err = io.ReadFull(f.body, make([]byte, 1))
	}
	if err != nil && err != io.EOF {
		return 0, err
	}
	if err == nil || !sumMatches(f.h, f.trlr()) {
		f.bad = true
		return 0, errCorrupt
	}
	f.close()
	return c, nil
}

// open starts reading the file at off.
func (d *Dragged) open(f *DragFile, off int64) error {
	ctx, tick, stop := stallGuard(d.j.ctx)
	q := url.Values{"share": {d.share}, "path": {f.remote}}
	if off > 0 {
		q.Set("offset", strconv.FormatInt(off, 10))
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://bunshare/v1/file?"+q.Encode(), nil)
	if err != nil {
		stop()
		return err
	}
	resp, err := d.n.client(d.peer).do(req)
	if err != nil {
		stop()
		return causeOf(ctx, err)
	}
	f.body, f.stop, f.tick, f.h, f.bad = resp.Body, stop, tick, sha256.New(), false
	f.trlr = func() string { return resp.Trailer.Get("X-Sha256") }
	mod := resp.Header.Get("X-Modified")
	if resp.Header.Get("X-Size") != strconv.FormatInt(f.Size, 10) || (mod != "" && mod != strconv.FormatInt(f.ModTime.UnixMilli(), 10)) {
		return errChanged
	}
	if off > 0 && resp.Header.Get("X-Offset") != strconv.FormatInt(off, 10) {
		// Bunshare before 0.1.2 always starts at the beginning.
		skip := make([]byte, chunk)
		for left := off; left > 0; {
			c, err := f.body.Read(skip[:min(left, chunk)])
			tick.Reset(stallTimeout)
			f.h.Write(skip[:c])
			if left -= int64(c); err != nil && left > 0 {
				return causeOf(ctx, err)
			}
		}
	}
	f.pos = off
	return nil
}

func (f *DragFile) close() {
	if f.body != nil {
		f.stop()
		f.body.Close()
		f.body = nil
	}
}
