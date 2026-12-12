package dragout

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type fake struct {
	files   []File
	data    map[string][]byte
	failAt  int64
	dropped atomic.Int32
	reads   atomic.Int32
	biggest atomic.Int64
	ended   chan bool
	result  chan bool
}

func (f *fake) Files() ([]File, error) { return f.files, nil }
func (f *fake) Dropped()               { f.dropped.Add(1) }
func (f *fake) End(ok bool)            { f.result <- ok; close(f.ended) } // twice would panic
func (f *fake) ReadAt(i int, b []byte, off int64) (int, error) {
	f.reads.Add(1)
	f.biggest.Store(max(f.biggest.Load(), int64(len(b))))
	d := f.data[f.files[i].Path]
	if f.failAt > 0 && off+int64(len(b)) > f.failAt {
		return 0, errors.New("lost it")
	}
	if off >= int64(len(d)) {
		return 0, io.EOF
	}
	return copy(b, d[off:]), nil
}

func newFake(data map[string][]byte, order ...string) *fake {
	f := &fake{data: data, ended: make(chan bool), result: make(chan bool, 1)}
	for _, p := range order {
		d, isFile := data[p]
		f.files = append(f.files, File{Path: p, Dir: !isFile, Size: int64(len(d)), ModTime: time.Date(2024, 5, 6, 7, 8, 10, 0, time.UTC)})
	}
	return f
}

func TestMain(m *testing.M) {
	if how := os.Getenv("DRAGOUT_HOW"); how != "" {
		b, _ := hex.DecodeString(how)
		err := takeAndDrop(b, os.Getenv("DRAGOUT_TO"), os.Getenv("DRAGOUT_CANCEL") != "", func(n int) { fmt.Println(n) })
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// dropElsewhere has a second process drop f on dir, and waits until it's done.
func dropElsewhere(t *testing.T, f *fake, dir string, cancel bool) (ok bool) {
	t.Helper()
	var cmd *exec.Cmd
	err := offer(f, func(how []byte) int {
		cmd = exec.Command(os.Args[0])
		cmd.Env = append(os.Environ(), "DRAGOUT_HOW="+hex.EncodeToString(how), "DRAGOUT_TO="+dir)
		if cancel {
			cmd.Env = append(cmd.Env, "DRAGOUT_CANCEL=1")
		}
		out, _ := cmd.StdoutPipe()
		if err := cmd.Start(); err != nil {
			t.Error(err)
			return 0
		}
		line, _ := bufio.NewReader(out).ReadString('\n')
		n, err := strconv.Atoi(strings.TrimSpace(line))
		if err != nil {
			t.Errorf("the other process said %q", line)
		}
		return n
	})
	if err != nil {
		t.Fatal(err)
	}
	select {
	case ok = <-f.result:
	case <-time.After(60 * time.Second):
		cmd.Process.Kill()
		t.Fatal("never finished")
	}
	if err := cmd.Wait(); err != nil {
		t.Error(err)
	}
	return ok
}

func TestDamagedCopyLeavesNothing(t *testing.T) {
	f := newFake(map[string][]byte{"big.bin": make([]byte, 5<<20)}, "big.bin")
	f.failAt = 3 << 20
	dir := t.TempDir()
	if dropElsewhere(t, f, dir, true) {
		t.Error("reported as fine")
	}
	if l, _ := os.ReadDir(dir); len(l) != 0 {
		t.Errorf("left behind: %v", l)
	}
}

func TestWindowsTakesTheFiles(t *testing.T) {
	big := bytes.Repeat([]byte("0123456789abcdef"), 4<<20) // 64 MB
	data := map[string][]byte{"top/big.bin": big, "top/sub/ünïcode 写真.txt": []byte("hi"), "top/sub/empty": {}, "one.txt": []byte("one")}
	f := newFake(data, "top", "top/sub", "top/big.bin", "top/sub/ünïcode 写真.txt", "top/sub/empty", "one.txt")
	dir := t.TempDir()
	start := time.Now()
	if !dropElsewhere(t, f, dir, false) || f.dropped.Load() != 1 {
		t.Error("not reported as dropped and done")
	}
	t.Logf("took %v, %d reads of up to %d bytes", time.Since(start), f.reads.Load(), f.biggest.Load())
	for p, d := range data {
		at := filepath.Join(dir, filepath.FromSlash(p))
		got, err := os.ReadFile(at)
		if err != nil || !bytes.Equal(got, d) {
			t.Errorf("%s: %v, %d bytes", p, err, len(got))
			continue
		}
		if fi, _ := os.Stat(at); !fi.ModTime().Equal(f.files[0].ModTime) {
			t.Errorf("%s: dated %v", p, fi.ModTime())
		}
	}
}
