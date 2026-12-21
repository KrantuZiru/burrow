package platform

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMoveOldData(t *testing.T) {
	moved := 0
	moveAutostart = func() { moved++ }
	defer func() { moveAutostart = moveOldAutostart }()
	base := t.TempDir()
	old, dir := filepath.Join(base, "Burrow"), filepath.Join(base, "Bunshare")

	if err := MoveOldData(dir); err != nil || moved != 0 {
		t.Fatalf("nothing to move: %v, %d", err, moved)
	}
	os.Mkdir(old, 0o700)
	for name, s := range map[string]string{"identity.key": "key", "config.json": "cfg", "burrow.log": "log"} {
		os.WriteFile(filepath.Join(old, name), []byte(s), 0o600)
	}

	f, err := os.OpenFile(filepath.Join(old, "instance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil || !tryLock(f) {
		t.Fatal("can't act as a running copy: ", err)
	}
	if err := MoveOldData(dir); err == nil || !strings.Contains(err.Error(), "still running") {
		t.Errorf("moved the settings of a running copy: %v", err)
	}
	f.Close()

	if err := MoveOldData(dir); err != nil || moved != 1 {
		t.Fatalf("%v, %d", err, moved)
	}
	for name, want := range map[string]string{"identity.key": "key", "config.json": "cfg", "bunshare.log": "log"} {
		if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != want {
			t.Errorf("%s = %q", name, b)
		}
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the old folder is still there")
	}

	// Never replaces settings that already exist.
	os.Mkdir(old, 0o700)
	os.WriteFile(filepath.Join(old, "identity.key"), []byte("other"), 0o600)
	if err := MoveOldData(dir); err != nil || moved != 1 {
		t.Errorf("%v, %d", err, moved)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, "identity.key")); string(b) != "key" {
		t.Error("existing settings were replaced")
	}
}
