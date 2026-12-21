package core

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// The heavy tests only run when BUNSHARE_STRESS is set.
func stress(t *testing.T) {
	if os.Getenv("BUNSHARE_STRESS") == "" {
		t.Skip("set BUNSHARE_STRESS=1 to run")
	}
}

// finish waits longer than waitTransfers does.
func finish(t testing.TB, n *Node, limit time.Duration) []Transfer {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		busy := false
		list := n.Transfers()
		for _, x := range list {
			busy = busy || x.State == Queued || x.State == Running
		}
		if !busy {
			return list
		}
	}
	t.Fatalf("still busy after %v", limit)
	return nil
}

// sums maps every file below dir to its checksum.
func sums(t testing.TB, dir string) map[string][32]byte {
	t.Helper()
	out := map[string][32]byte{}
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		h := sha256.New()
		if _, err := io.Copy(h, f); err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		out[filepath.ToSlash(rel)] = [32]byte(h.Sum(nil))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func same(t testing.TB, what string, want, got map[string][32]byte) {
	t.Helper()
	bad := 0
	for k, v := range want {
		if got[k] != v {
			bad++
		}
	}
	if bad > 0 || len(want) != len(got) {
		t.Errorf("%s: %d of %d files are missing or wrong, %d arrived", what, bad, len(want), len(got))
	}
}

func makeTree(t testing.TB, dir string, files, maxSize int) {
	t.Helper()
	for i := range files {
		p := filepath.Join(dir, fmt.Sprintf("d%02d", i%20), fmt.Sprintf("s%d", i%3), fmt.Sprintf("file %05d.bin", i))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, noise(rand.IntN(maxSize+1)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// The connection is cut again and again, so that starting over each time would
// never finish. Downloads carry on from where they were.
func TestDownloadCarriesOn(t *testing.T) {
	quickRetries(t)
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	data := noise(20 << 20)
	write(t, filepath.Join(dir, "f.bin"), data)
	w := newWire(t, b.addrT()[0])
	var cuts atomic.Int64
	w.edit = func(up bool, at int64, _ []byte) bool {
		if !up && at > 2<<20 {
			cuts.Add(1)
			return false
		}
		return true
	}
	through(t, a, b, w.addr)
	a.Download(b.ID(), id, "", []Entry{{Name: "f.bin", Size: int64(len(data))}})
	x := finish(t, a, time.Minute)[0]
	if got, _ := os.ReadFile(x.SavedAs); x.State != Finished || !bytes.Equal(got, data) || x.Done != int64(len(data)) {
		t.Fatalf("%+v", x)
	}
	if cuts.Load() < 6 {
		t.Errorf("only %d cuts", cuts.Load())
	}
}

// If the file changes while the connection is down, the halves aren't mixed.
func TestCarryingOnNeverMixesVersions(t *testing.T) {
	quickRetries(t)
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	old, fresh := noise(8<<20), noise(8<<20) // the same size
	p := filepath.Join(dir, "f.bin")
	write(t, p, old)
	os.Chtimes(p, time.Unix(1e9, 0), time.Unix(1e9, 0))
	w := newWire(t, b.addrT()[0])
	var once sync.Once
	w.edit = func(up bool, at int64, _ []byte) bool {
		cut := false
		if !up && at > 3<<20 {
			once.Do(func() { cut = true })
		}
		if cut { // replaced the way editors do it, because the old one may still be open
			os.WriteFile(p+".new", fresh, 0o644)
			for range 200 {
				if os.Rename(p+".new", p) == nil {
					break
				}
				os.Rename(p, p+".old")
			}
		}
		return !cut
	}
	through(t, a, b, w.addr)
	a.Download(b.ID(), id, "", []Entry{{Name: "f.bin", Size: int64(len(old))}})
	x := finish(t, a, time.Minute)[0]
	got, _ := os.ReadFile(x.SavedAs)
	if now, _ := os.ReadFile(p); !bytes.Equal(now, fresh) {
		t.Fatal("the test couldn't replace the file")
	}
	if x.State != Finished || !bytes.Equal(got, fresh) || x.Done != int64(len(fresh)) {
		t.Fatalf("new version %v, old version %v, %+v", bytes.Equal(got, fresh), bytes.Equal(got, old), x)
	}
}

// Four devices all copy to and from each other at once, over a network that
// keeps dropping connections. Everything must arrive exactly once and intact.
func TestStressEveryoneAtOnceOnABadNetwork(t *testing.T) {
	stress(t)
	quickRetries(t)
	retryWaits = []time.Duration{time.Millisecond, 5 * time.Millisecond, 20 * time.Millisecond, 50 * time.Millisecond, 100 * time.Millisecond, 200 * time.Millisecond}
	const devices = 4
	var nodes [devices]*Node
	for i := range nodes {
		nodes[i] = newNode(t, "node"+strconv.Itoa(i))
	}
	src := filepath.Join(t.TempDir(), "tree")
	makeTree(t, src, 300, 200_000)
	write(t, filepath.Join(src, "big.bin"), noise(12<<20))
	want := sums(t, src)

	var cuts atomic.Int64
	inbox := [devices]string{}
	ids := [devices]string{}
	for i, n := range nodes {
		inbox[i] = t.TempDir()
		id, err := n.AddShare(inbox[i])
		if err != nil {
			t.Fatal(err)
		}
		ids[i] = id
	}
	for i, a := range nodes {
		for k, b := range nodes {
			if i < k {
				pairNodes(t, a, b)
			}
		}
	}
	for i, a := range nodes {
		for k, b := range nodes {
			if i == k {
				continue
			}
			if err := b.SetAccess(ids[k], a.ID(), AccessWrite); err != nil {
				t.Fatal(err)
			}
			w := newWire(t, b.addrT()[0])
			w.edit = func(bool, int64, []byte) bool {
				if rand.IntN(4000) == 0 {
					cuts.Add(1)
					return false
				}
				return true
			}
			through(t, a, b, w.addr)
		}
	}
	for i, a := range nodes {
		for k, b := range nodes {
			if i != k {
				a.Upload(b.ID(), ids[k], "", []string{src})
			}
		}
	}
	for i, a := range nodes {
		for _, x := range finish(t, a, 3*time.Minute) {
			if x.State != Finished {
				t.Errorf("node%d: %s to %s: %s", i, x.Name, x.Peer, x.Err)
			}
		}
	}
	for i := range nodes {
		got, _ := os.ReadDir(inbox[i])
		if len(got) != devices-1 {
			t.Errorf("node%d has %d folders", i, len(got))
		}
		for _, d := range got {
			same(t, fmt.Sprintf("node%d %s", i, d.Name()), want, sums(t, filepath.Join(inbox[i], d.Name())))
		}
	}
	t.Logf("%d connections were cut", cuts.Load())
	if cuts.Load() == 0 {
		t.Error("no connection was cut")
	}
}

// Transfers are started, cancelled, and cut off by the owner over and over. No
// half files, stuck transfers or leaks may remain.
func TestStressCancelAndRevoke(t *testing.T) {
	stress(t)
	quickRetries(t)
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessWrite)
	src := filepath.Join(t.TempDir(), "tree")
	makeTree(t, src, 60, 300_000)
	os.CopyFS(filepath.Join(dir, "remote"), os.DirFS(src))
	runtime.GC()
	before := runtime.NumGoroutine()
	for i := range 150 {
		if i%2 == 0 {
			a.Upload(b.ID(), id, "", []string{src})
		} else {
			a.Download(b.ID(), id, "", []Entry{{Name: "remote", Dir: true}})
		}
		time.Sleep(time.Duration(rand.IntN(30)) * time.Millisecond)
		switch i % 3 {
		case 0:
			for _, x := range a.Transfers() {
				a.CancelTransfer(x.ID)
			}
		case 1:
			b.SetAccess(id, a.ID(), "")
			b.SetAccess(id, a.ID(), AccessWrite)
		}
	}
	finish(t, a, 2*time.Minute)
	for _, d := range []string{dir, a.Config().DownloadDir} {
		filepath.WalkDir(d, func(p string, e os.DirEntry, _ error) error {
			if strings.HasSuffix(p, ".part") {
				t.Errorf("left over: %s", p)
			}
			return nil
		})
	}
	a.ClearTransfers()
	a.Upload(b.ID(), id, "", []string{src})
	if x := finish(t, a, time.Minute); x[0].State != Finished {
		t.Errorf("doesn't work any more afterwards: %+v", x)
	}
	a.client(b.ID()).close()
	after := 0
	for range 50 {
		if after = runtime.NumGoroutine(); after <= before+10 {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Logf("goroutines: %d before, %d after", before, after)
	if after > before+10 {
		t.Error("something is still running")
	}
}

// Another machine floods the port with junk and half-open connections while a
// paired device is copying.
func TestStressFlood(t *testing.T) {
	stress(t)
	if runtime.GOOS == "darwin" {
		t.Skip("needs a second loopback address")
	}
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	data := noise(100 << 20)
	write(t, filepath.Join(dir, "f.bin"), data)
	ctx, stop := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	var tries atomic.Int64
	d := net.Dialer{Timeout: time.Second, LocalAddr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 66)}}
	for range 100 {
		wg.Go(func() {
			for ctx.Err() == nil {
				c, err := d.DialContext(ctx, "tcp4", b.addrT()[0])
				if err != nil {
					time.Sleep(time.Millisecond)
					continue
				}
				tries.Add(1)
				switch rand.IntN(3) {
				case 0:
					c.Write(noise(3000))
				case 1:
					c.Write([]byte("\x16\x03\x01\x02\x00\x01")) // a TLS hello that never ends
				}
				time.Sleep(time.Duration(rand.IntN(200)) * time.Millisecond)
				c.Close()
			}
		})
	}
	start := time.Now()
	for range 5 {
		a.client(b.ID()).close() // has to get a new connection in, too
		a.Download(b.ID(), id, "", []Entry{{Name: "f.bin", Size: int64(len(data))}})
		finish(t, a, time.Minute)
	}
	took := time.Since(start)
	stop()
	wg.Wait()
	for _, x := range a.Transfers() {
		if x.State != Finished {
			t.Errorf("%+v", x)
			continue
		}
		if got, _ := os.ReadFile(x.SavedAs); !bytes.Equal(got, data) {
			t.Errorf("%s is wrong", x.SavedAs)
		}
	}
	t.Logf("%d junk connections, 5 copies of 100 MB in %v", tries.Load(), took.Round(time.Millisecond))
}

// A file bigger than 4 GB, where 32-bit counters would wrap, without using much memory.
func TestStressHugeFile(t *testing.T) {
	stress(t)
	a, b := newNode(t, "a"), newNode(t, "b")
	pairNodes(t, a, b)
	id, dir := shareDir(t, b, a, AccessRead)
	const size = 5<<30 + 12345
	f, err := os.Create(filepath.Join(dir, "huge.bin"))
	if err != nil {
		t.Fatal(err)
	}
	block := noise(8 << 20)
	for left := int64(size); left > 0; left -= int64(len(block)) {
		block[0]++
		if _, err := f.Write(block[:min(left, int64(len(block)))]); err != nil {
			t.Fatal(err)
		}
	}
	f.Close()
	block = nil
	runtime.GC()
	var peak atomic.Uint64
	done := make(chan struct{})
	go func() {
		var m runtime.MemStats
		for {
			select {
			case <-done:
				return
			case <-time.After(100 * time.Millisecond):
				runtime.ReadMemStats(&m)
				peak.Store(max(peak.Load(), m.HeapInuse))
			}
		}
	}()
	start := time.Now()
	a.Download(b.ID(), id, "", []Entry{{Name: "huge.bin", Size: size}})
	x := finish(t, a, 3*time.Minute)[0]
	took := time.Since(start)
	close(done)
	if fi, err := os.Stat(x.SavedAs); x.State != Finished || err != nil || fi.Size() != size {
		t.Fatalf("%+v %v", x, err)
	}
	same(t, "huge file", sums(t, dir), sums(t, a.Config().DownloadDir))
	t.Logf("%.0f MB/s, at most %d MB of memory", float64(size)/1e6/took.Seconds(), peak.Load()>>20)
	if peak.Load() > 200<<20 {
		t.Error("uses too much memory")
	}
}

// What a transfer costs. "lan" adds the 2 ms round trip of ordinary Wi-Fi.
func BenchmarkSpeed(b *testing.B) {
	for _, c := range []struct {
		name        string
		files, size int
		wait        time.Duration
	}{
		{"big", 1, 1 << 30, 0},
		{"small", 1000, 8 << 10, 0},
		{"small-lan", 300, 8 << 10, time.Millisecond},
		{"photos-lan", 60, 3 << 20, time.Millisecond},
	} {
		src := filepath.Join(b.TempDir(), "src")
		os.Mkdir(src, 0o755)
		data := noise(c.size)
		for i := range c.files {
			os.WriteFile(filepath.Join(src, fmt.Sprintf("%04d.bin", i)), data, 0o644)
		}
		for _, up := range []bool{false, true} {
			dir := map[bool]string{false: "down", true: "up"}[up]
			b.Run(c.name+"/"+dir, func(b *testing.B) {
				x, y := newNode(b, "x"), newNode(b, "y")
				pairNodes(b, x, y)
				id, share := shareDir(b, y, x, AccessWrite)
				os.CopyFS(filepath.Join(share, "src"), os.DirFS(src))
				if c.wait > 0 {
					w := newWire(b, y.addrT()[0])
					w.wait = c.wait
					through(b, x, y, w.addr)
				}
				x.Shares(y.ID())
				b.SetBytes(int64(c.files * c.size))
				b.ResetTimer()
				for range b.N {
					if up {
						x.Upload(y.ID(), id, "", []string{src})
					} else {
						x.Download(y.ID(), id, "", []Entry{{Name: "src", Dir: true}})
					}
					for _, t := range finish(b, x, 3*time.Minute) {
						if t.State != Finished {
							b.Fatalf("%+v", t)
						}
					}
				}
				b.ReportMetric(float64(c.files*b.N)/b.Elapsed().Seconds(), "files/s")
			})
		}
	}
}
