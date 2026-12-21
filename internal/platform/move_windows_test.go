package platform

import (
	"os"
	"testing"

	"golang.org/x/sys/windows/registry"
)

// It changes the real list of startup apps, so it only runs on GitHub.
func TestMoveOldAutostart(t *testing.T) {
	if os.Getenv("GITHUB_ACTIONS") == "" || os.Getenv("BUNSHARE_STORE_TEST") != "" {
		t.Skip("only on GitHub")
	}
	run, _, err := registry.CreateKey(registry.CURRENT_USER, runKey, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer run.Close()
	approved, _, err := registry.CreateKey(registry.CURRENT_USER, approvedKey, registry.ALL_ACCESS)
	if err != nil {
		t.Fatal(err)
	}
	defer approved.Close()

	moveOldAutostart()
	if Autostart() {
		t.Error("switched on although the old copy wasn't")
	}
	for state, want := range map[byte]bool{2: true, 3: false} { // on, off in Task Manager
		run.SetStringValue("Burrow", `"C:\old\burrow.exe" --hidden`)
		approved.SetBinaryValue("Burrow", []byte{state, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0})
		moveOldAutostart()
		if Autostart() != want {
			t.Errorf("state %d: starts at sign-in = %v", state, !want)
		}
		if _, _, err := run.GetStringValue("Burrow"); err == nil {
			t.Error("the old entry is still there")
		}
		SetAutostart(false)
	}
}
