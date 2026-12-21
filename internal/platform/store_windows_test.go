package platform

import (
	"os"
	"strings"
	"testing"
)

// The build workflow runs this twice: normally, and inside the installed
// package with BUNSHARE_STORE_TEST set, where the Windows calls can work.
func TestStoreVersion(t *testing.T) {
	if os.Getenv("BUNSHARE_STORE_TEST") == "" {
		if FromStore() || StoreDataDir() != "" || StartedAtSignIn() {
			t.Error("an ordinary copy thinks it came from the Store")
		}
		return
	}
	if !FromStore() || !strings.Contains(StoreDataDir(), `\Packages\`) || !FirewallReady() {
		t.Fatalf("package %q, data %q", packageFamily(), StoreDataDir())
	}
	if StartedAtSignIn() {
		t.Error("thinks it was started at sign-in")
	}
	if Autostart() {
		t.Error("starts at sign-in without being asked to")
	}
	for _, on := range []bool{true, true, false, true, false} {
		if err := SetAutostart(on); err != nil || Autostart() != on {
			t.Errorf("set %v: %v, now %v", on, err, Autostart())
		}
	}
}
