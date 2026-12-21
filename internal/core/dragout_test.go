package core

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math/rand/v2"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// drain reads a file the way Explorer does, in pieces from the start.
func drain(d *Dragged, i int) ([]byte, error) {
	var out []byte
	buf := make([]byte, 70_001)
	for {
		n, err := d.ReadAt(i, buf, int64(len(out)))
		out = append(out, buf[:n]...)
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return out, err
		}
	}
}

func noise(n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte(rand.Uint32())
	}
	return b
}

func TestDragOut(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	want := map[string][]byte{"top/big.bin": noise(3_000_000), "top/sub/empty": {}, "top/sub/small": []byte("hi"), "one.txt": []byte("one")}
	for p, c := range want {
		write(t, filepath.Join(dir, filepath.FromSlash(p)), c)
	}
	list, err := a.List(t.Context(), b.ID(), id, "")
	if err != nil {
		t.Fatal(err)
	}
	d := a.DragOut(b.ID(), id, "", list)
	files, err := d.Files()
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Transfers()) != 0 {
		t.Fatal("listed as a transfer before anything was dropped")
	}
	seen := map[string]bool{"": true}
	for i, f := range files {
		if parent := strings.TrimSuffix(filepath.ToSlash(filepath.Dir(f.Path)), "."); !seen[parent] {
			t.Errorf("%s comes before its folder", f.Path)
		}
		seen[f.Path] = true
		if f.Dir {
			continue
		}
		got, err := drain(d, i)
		if c, ok := want[f.Path]; !ok || err != nil || !bytes.Equal(got, c) {
			t.Errorf("%s: %v, %d bytes", f.Path, err, len(got))
		}
		delete(want, f.Path)
	}
	if len(want) != 0 {
		t.Errorf("missing: %d files", len(want))
	}
	// Reading somewhere in the middle again is allowed, and isn't counted twice.
	for i, f := range files {
		if f.Path == "top/big.bin" {
			if n, err := d.ReadAt(i, make([]byte, 10), 1_000_000); n != 10 || err != nil {
				t.Errorf("%d %v", n, err)
			}
		}
	}
	d.End(true)
	if x := waitTransfers(t, a)[0]; x.State != Finished || x.Files != 4 || x.Done != 3_000_005 || x.Name != list[0].Name+" and 1 more" {
		t.Errorf("%+v", x)
	}
}

func TestDragOutCancelled(t *testing.T) {
	a, b := newNode(t, "A"), newNode(t, "B")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	write(t, filepath.Join(dir, "f"), noise(2_000_000))
	e := []Entry{}
	e, _ = a.List(t.Context(), b.ID(), id, "")

	a.DragOut(b.ID(), id, "", e).End(false) // let go over nothing
	if x := a.Transfers(); len(x) != 0 {
		t.Fatalf("%+v", x)
	}
	d := a.DragOut(b.ID(), id, "", e) // cancelled in Explorer halfway
	d.ReadAt(0, make([]byte, 1000), 0)
	d.End(false)
	if x := waitTransfers(t, a); len(x) != 1 || x[0].State != Cancelled {
		t.Fatalf("%+v", x)
	}
	d = a.DragOut(b.ID(), id, "", e) // cancelled in Bunshare halfway
	d.ReadAt(0, make([]byte, 1000), 0)
	for _, x := range a.Transfers() {
		a.CancelTransfer(x.ID)
	}
	waitTransfers(t, a)
	if _, err := drain(d, 0); err == nil {
		t.Fatal("kept going after it was cancelled")
	}
}

// flaky serves one 1 MB file and cuts the first connections off partway.
func flaky(t *testing.T, payload []byte, cuts int32, old, corrupt bool) (id, addr string, asked *atomic.Int64) {
	var tries atomic.Int32
	asked = new(atomic.Int64)
	id, addr = hostile(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/file" { // pings
			return
		}
		off, _ := strconv.Atoi(r.URL.Query().Get("offset"))
		w.Header().Set("X-Size", strconv.Itoa(len(payload)))
		w.Header().Set("Trailer", "X-Sha256")
		if old {
			off = 0
		} else if off > 0 {
			w.Header().Set("X-Offset", strconv.Itoa(off))
		}
		rest := payload[off:]
		if n := tries.Add(1); n <= cuts {
			w.Write(rest[:min(300_000*int(n), len(rest))])
			w.(http.Flusher).Flush()
			time.Sleep(50 * time.Millisecond) // or Windows throws away what was sent
			panic(http.ErrAbortHandler)
		}
		asked.Store(int64(len(rest)))
		w.Write(rest)
		sum := sha256.Sum256(rest)
		if corrupt {
			sum[0]++
		}
		w.Header().Set("X-Sha256", hex.EncodeToString(sum[:]))
	})
	return
}

func TestDragOutResumes(t *testing.T) {
	quickRetries(t)
	for _, old := range []bool{false, true} {
		a, payload := newNode(t, "A"), noise(1<<20)
		id, addr, asked := flaky(t, payload, 2, old, false)
		a.addPeer(id, "flaky", addr)
		d := a.DragOut(id, "s", "", []Entry{{Name: "f", Size: 1 << 20}})
		got, err := drain(d, 0)
		d.End(true)
		if err != nil || !bytes.Equal(got, payload) {
			t.Fatalf("old %v: %v, %d bytes", old, err, len(got))
		}
		if x := waitTransfers(t, a)[0]; x.State != Finished || x.Done != 1<<20 {
			t.Errorf("%+v", x)
		}
		if !old && asked.Load() > 1<<19 {
			t.Errorf("started over instead of picking up: %d bytes", asked.Load())
		}
	}
}

func TestDragOutNeverHandsOverADamagedFile(t *testing.T) {
	quickRetries(t)
	a, payload := newNode(t, "A"), noise(1<<20)
	id, addr, _ := flaky(t, payload, 0, false, true)
	a.addPeer(id, "bad", addr)
	d := a.DragOut(id, "s", "", []Entry{{Name: "f", Size: 1 << 20}})
	got, err := drain(d, 0)
	if !errors.Is(err, errCorrupt) || len(got) >= 1<<20 {
		t.Fatalf("%v after %d bytes", err, len(got))
	}
	// Asking for only the end must not get around the check.
	if n, err := d.ReadAt(0, make([]byte, 1<<20), int64(len(got))); err == nil || n > 0 {
		t.Fatalf("%d bytes, %v", n, err)
	}
	d.End(false)
	if x := waitTransfers(t, a)[0]; x.State != Failed {
		t.Errorf("%+v", x)
	}
}

func TestDragOutNamesAreMadeSafe(t *testing.T) {
	a := newNode(t, "A")
	evil := []string{"../../up.exe", `..\..\Startup\x.exe`, "C:x", "NUL", "desktop.ini", "..", "Same", "same", strings.Repeat("long", 60)}
	id, addr := hostile(t, func(w http.ResponseWriter, r *http.Request) {
		var l []Entry
		if p := r.URL.Query().Get("path"); p == "top" || p == "top/deep" {
			for _, n := range evil {
				l = append(l, Entry{Name: n, Size: 1})
			}
			if p == "top" {
				l = append(l, Entry{Name: "deep", Dir: true})
			}
		}
		writeJSON(w, l)
	})
	a.addPeer(id, "evil", addr)
	d := a.DragOut(id, "s", "", []Entry{{Name: "top", Dir: true}, {Name: `..\x`, Size: 1}})
	defer d.End(false)
	files, err := d.Files()
	if err != nil || len(files) < 15 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	seen := map[string]bool{}
	for _, f := range files {
		if low := strings.ToLower(f.Path); seen[low] || len(f.Path) > maxDragPath {
			t.Errorf("bad path %q", f.Path)
		} else {
			seen[low] = true
		}
		for _, part := range strings.Split(f.Path, "/") {
			if part != portableName(part) {
				t.Errorf("unsafe %q in %q", part, f.Path)
			}
		}
	}
}
