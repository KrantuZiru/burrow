package main

import (
	"encoding/xml"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestStoreFiles(t *testing.T) {
	t.Chdir("../..")
	dir := t.TempDir()
	manifest := filepath.Join(dir, "AppxManifest.xml")
	id := struct{ Name, DisplayName, Publisher, PublisherDisplayName, Version string }{"N", "Bunshare", "CN=X", "P", "1.2.3"}
	if err := fill("assets/store/AppxManifest.xml", manifest, id); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(manifest)
	d := xml.NewDecoder(strings.NewReader(string(b)))
	for {
		if _, err := d.Token(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(string(b), `Version="1.2.3.0"`) || strings.Contains(string(b), "{{.") {
		t.Errorf("not filled in: %s", b)
	}
	if err := storeImages(dir); err != nil {
		t.Fatal(err)
	}
	for name, size := range map[string]int{"small.png": 44, "medium.png": 150, "store.png": 50} {
		f, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		c, err := png.DecodeConfig(f)
		f.Close()
		if err != nil || c.Width != size || c.Height != size {
			t.Errorf("%s: %v %v", name, c, err)
		}
	}
}
