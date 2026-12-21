package main

import (
	"os/exec"
	"strings"
	"testing"
)

// Microsoft updates the Store version, so the updater must not be in it.
func TestStoreVersionHasNoUpdater(t *testing.T) {
	for tags, want := range map[string]bool{"": true, "store": false} {
		c := exec.Command("go", "list", "-deps", "-tags", tags, ".")
		c.Dir = "../.."
		b, err := c.Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(b), "bunshare/internal/update\n"); got != want {
			t.Errorf("tags %q: has the updater: %v", tags, got)
		}
	}
}
