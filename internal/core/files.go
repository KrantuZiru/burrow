package core

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// Everything here treats names from the other device as hostile, in both
// directions: a device you download from could lie about names just as easily
// as one that uploads to you. There are two independent layers: names are
// checked here, and every file is opened through os.Root, which refuses to
// leave the folder even through a symlink or junction.

const (
	ownPrefix = ".bunshare-"
	trashDir  = ".bunshare-trash"
	oldPrefix = ".burrow-" // before the app was renamed
	oldTrash  = ".burrow-trash"
	maxDepth  = 64
	maxList   = 200_000
)

var (
	errBadPath = errors.New("that path isn't allowed")
	errTooMany = errors.New("that folder has too many items in it")
	errCorrupt = errors.New("the file arrived damaged and was discarded")
)

type Entry struct {
	Name    string    `json:"name"`
	Dir     bool      `json:"dir,omitempty"`
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mod"`
}

// isOwn reports whether s is one of the app's own hidden files or folders.
func isOwn(s string) bool {
	s = strings.ToLower(s)
	return strings.HasPrefix(s, ownPrefix) || strings.HasPrefix(s, oldPrefix)
}

// nameOK reports whether s is one ordinary file name on this system.
func nameOK(s string) bool {
	if s == "" || s == "." || s == ".." || len(s) > 1024 || !utf8.ValidString(s) || strings.ContainsAny(s, "/\x00") {
		return false
	}
	if isOwn(s) {
		return false
	}
	if runtime.GOOS == "windows" {
		return windowsNameOK(s)
	}
	return true
}

// windowsNameOK rejects separators, alternate data streams (a:b), device names
// (CON, NUL.txt), and trailing dots or spaces, which Windows silently drops.
func windowsNameOK(s string) bool {
	if strings.ContainsAny(s, `\/:*?"<>|`) || strings.HasSuffix(s, ".") || strings.HasSuffix(s, " ") {
		return false
	}
	for _, r := range s {
		if r < 32 {
			return false
		}
	}
	return !isDeviceName(s)
}

func isDeviceName(s string) bool {
	base, _, _ := strings.Cut(s, ".")
	base = strings.ToUpper(strings.TrimRight(base, " "))
	switch base {
	case "CON", "PRN", "AUX", "NUL", "CONIN$", "CONOUT$":
		return true
	}
	for _, p := range []string{"COM", "LPT"} {
		if rest, ok := strings.CutPrefix(base, p); ok && utf8.RuneCountInString(rest) == 1 && strings.Contains("0123456789¹²³", rest) {
			return true
		}
	}
	return false
}

// portableName turns a name from another device into one that is safe to
// create on any system.
func portableName(s string) string {
	s = strings.Map(func(r rune) rune {
		if r < 32 || r == utf8.RuneError || strings.ContainsRune(`\/:*?"<>|`, r) || unicode.Is(unicode.Bidi_Control, r) {
			return '_'
		}
		return r
	}, s)
	s = strings.TrimRight(s, ". ")
	for len(s) > 200 {
		ext := path.Ext(s)
		if len(ext) > 20 {
			ext = ""
		}
		cut := 200 - len(ext)
		for !utf8.RuneStart(s[cut]) {
			cut--
		}
		s = s[:cut] + ext
	}
	low := strings.ToLower(s)
	// desktop.ini and autorun.inf make Windows act on a folder just by showing it.
	if s == "" || isDeviceName(s) || isOwn(low) || low == "desktop.ini" || low == "autorun.inf" {
		s = "_" + s
	}
	return s
}

// cleanName makes a device or share name safe to show.
func cleanName(s string) string {
	s = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, ""))
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > 40 {
		s = string(r[:40])
	}
	if s == "" {
		s = "Unnamed device"
	}
	return s
}

// resolve turns a slash-separated path from another device into a local path
// relative to the share. "" is the share itself.
func resolve(root *os.Root, p string) (string, error) {
	if p == "" {
		return ".", nil
	}
	parts := strings.Split(p, "/")
	if len(parts) > maxDepth {
		return "", errBadPath
	}
	for _, s := range parts {
		if !nameOK(s) {
			return "", errBadPath
		}
	}
	// nameOK already blocks the trash folder by name; this also blocks it under
	// a Windows short name such as BUNSHARE~1.
	for _, own := range []string{trashDir, oldTrash} {
		if t, err := root.Lstat(own); err == nil {
			if fi, err := root.Stat(parts[0]); err == nil && os.SameFile(t, fi) {
				return "", errBadPath
			}
		}
	}
	return filepath.Join(parts...), nil
}

func listDir(root *os.Root, dir string) ([]Entry, error) {
	f, err := root.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	found, err := f.ReadDir(maxList + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if len(found) > maxList { // never pretend a shortened list is all of it
		return nil, errTooMany
	}
	out := make([]Entry, 0, len(found))
	for _, d := range found {
		name := d.Name()
		if !nameOK(name) {
			continue
		}
		// Ordinary files and folders come with their details, which is far
		// faster than opening each one. Anything else is followed, and links
		// that leave the share fail there, so they aren't even listed.
		fi, err := d.Info()
		if err == nil && !fi.IsDir() && !fi.Mode().IsRegular() {
			fi, err = root.Stat(filepath.Join(dir, name))
		}
		if err != nil || !(fi.IsDir() || fi.Mode().IsRegular()) {
			continue
		}
		e := Entry{Name: name, Dir: fi.IsDir(), ModTime: fi.ModTime()}
		if !e.Dir {
			e.Size = fi.Size()
		}
		out = append(out, e)
	}
	return out, nil
}

func openRegular(root *os.Root, p string) (*os.File, os.FileInfo, error) {
	fi, err := root.Stat(p)
	if err != nil {
		return nil, nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, nil, errors.New("not a file")
	}
	f, err := root.Open(p)
	if err != nil {
		return nil, nil, err
	}
	if fi, err = f.Stat(); err == nil && !fi.Mode().IsRegular() {
		err = errors.New("not a file")
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, fi, nil
}

// unique calls try with name, "name (2)", "name (3)"... until one is free.
func unique(root *os.Root, dir, name string, isDir bool, try func(p string) error) (string, error) {
	name = portableName(name)
	ext := path.Ext(name)
	if isDir || ext == name {
		ext = ""
	}
	stem := strings.TrimSuffix(name, ext)
	for i := 1; i < 10_000; i++ {
		cand := name
		if i > 1 {
			cand = fmt.Sprintf("%s (%d)%s", stem, i, ext)
		}
		p := filepath.Join(dir, cand)
		if _, err := root.Lstat(p); err == nil {
			continue
		}
		err := try(p)
		if errors.Is(err, os.ErrExist) {
			continue
		}
		return cand, err
	}
	return "", errors.New("too many files with the same name")
}

// mkdirReuse makes a folder, or uses the one that is already there. It is for
// folders inside one that this same transfer just made.
func mkdirReuse(root *os.Root, dir, name string) (string, error) {
	name = portableName(name)
	p := filepath.Join(dir, name)
	err := root.Mkdir(p, 0o755)
	if errors.Is(err, os.ErrExist) {
		if fi, serr := root.Lstat(p); serr == nil && fi.IsDir() {
			return name, nil
		}
		return mkdirUnique(root, dir, name)
	}
	return name, err
}

func mkdirUnique(root *os.Root, dir, name string) (string, error) {
	return unique(root, dir, name, true, func(p string) error { return root.Mkdir(p, 0o755) })
}

func randHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// receive writes src into dir under name (or "name (2)" if taken) and returns
// the name used. Existing files are never replaced, and nothing appears under
// its real name until the size and checksum are right. size -1 means unknown.
func receive(root *os.Root, dir, name string, src io.Reader, size int64, mod time.Time, wantHash func() string) (string, error) {
	tmp := filepath.Join(dir, ownPrefix+randHex(8)+".part")
	f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
	if err != nil {
		return "", err
	}
	keep := false
	defer func() {
		if !keep {
			root.Remove(tmp)
		}
	}()
	h := sha256.New()
	if size >= 0 {
		src = io.LimitReader(src, size+1)
	}
	n, err := io.CopyBuffer(struct{ io.Writer }{io.MultiWriter(f, h)}, struct{ io.Reader }{src}, make([]byte, 256<<10))
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if (size >= 0 && n != size) || !sumMatches(h, wantHash()) {
		return "", errCorrupt
	}
	if !mod.IsZero() {
		root.Chtimes(tmp, mod, mod) // cosmetic, so a failure doesn't matter
	}
	// Claim the name with an empty file first: creating with O_EXCL can't
	// replace anything, which a rename on its own could.
	final, err := unique(root, dir, name, false, func(p string) error {
		c, err := root.OpenFile(p, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o644)
		if err != nil {
			return err
		}
		c.Close()
		if err := root.Rename(tmp, p); err != nil {
			root.Remove(p)
			return err
		}
		return nil
	})
	if err != nil {
		return "", err
	}
	keep = true
	return final, nil
}

func sumMatches(h hash.Hash, want string) bool {
	return want != "" && hex.EncodeToString(h.Sum(nil)) == want
}

// trash moves an item into a hidden folder in the share, where its owner can
// get it back.
func trash(root *os.Root, p string) error {
	if p == "." {
		return errBadPath
	}
	if err := root.Mkdir(trashDir, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	to := time.Now().Format("2006-01-02 150405 ") + randHex(3) + " " + filepath.Base(p)
	return root.Rename(p, filepath.Join(trashDir, to))
}

// overlaps reports whether a and b are the same folder or one holds the other.
func overlaps(a, b string) bool {
	return within(a, b) || within(b, a)
}

func within(parent, child string) bool {
	pi, err := os.Stat(parent)
	if err != nil {
		return false
	}
	if real, err := filepath.EvalSymlinks(child); err == nil {
		child = real
	}
	child, err = filepath.Abs(child)
	if err != nil {
		return false
	}
	for {
		if ci, err := os.Stat(child); err == nil && os.SameFile(pi, ci) {
			return true
		}
		up := filepath.Dir(child)
		if up == child {
			return false
		}
		child = up
	}
}
