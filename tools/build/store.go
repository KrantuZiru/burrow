package main

import (
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"text/template"

	"bunshare/internal/core"

	"golang.org/x/image/draw"
)

// kitTool finds a program from the Windows SDK, newest version first.
func kitTool(name string) string {
	found, _ := filepath.Glob(filepath.Join(os.Getenv("ProgramFiles(x86)"), "Windows Kits", "10", "bin", "10.*", "x64", name))
	if len(found) == 0 {
		return ""
	}
	return slices.Max(found)
}

func canStore() string {
	if runtime.GOOS != "windows" {
		return "the Store package can only be made on Windows"
	}
	if kitTool("makeappx.exe") == "" || kitTool("makepri.exe") == "" {
		return "needs the Windows SDK (makeappx). GitHub's machines have it, so push and let the workflow do it"
	}
	return needCC()
}

// buildStore makes the package to upload to the Microsoft Store. It isn't
// signed, because the Store does that, so it can't be installed directly.
func buildStore(out string) error {
	b, err := os.ReadFile("assets/store/identity.json")
	if err != nil {
		return err
	}
	// From Partner Center > Product identity. These aren't secret.
	var id struct{ Name, DisplayName, Publisher, PublisherDisplayName, Version string }
	if err := json.Unmarshal(b, &id); err != nil {
		return fmt.Errorf("assets/store/identity.json: %w", err)
	}
	id.Version = core.Version

	dir := filepath.Join(out, "package")
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Join(dir, "images"), 0o755); err != nil {
		return err
	}
	if err := buildExe(dir, "store"); err != nil { // without the updater
		return err
	}
	if err := fill("assets/store/AppxManifest.xml", filepath.Join(dir, "AppxManifest.xml"), id); err != nil {
		return err
	}
	if err := storeImages(filepath.Join(dir, "images")); err != nil {
		return err
	}
	// The index lets Windows choose between the sizes of an image.
	conf := filepath.Join(out, "priconfig.xml")
	defer os.Remove(conf)
	pri := kitTool("makepri.exe")
	if err := run(nil, pri, "createconfig", "/cf", conf, "/dq", "en-US", "/o"); err != nil {
		return err
	}
	if err := run(nil, pri, "new", "/pr", dir, "/cf", conf, "/mn", filepath.Join(dir, "AppxManifest.xml"), "/of", filepath.Join(dir, "resources.pri"), "/o"); err != nil {
		return err
	}
	return run(nil, kitTool("makeappx.exe"), "pack", "/o", "/d", dir, "/p", filepath.Join(out, "bunshare.msix"))
}

// fill copies a file, filling in the parts in double braces.
func fill(from, to string, values any) error {
	t, err := template.ParseFiles(from)
	if err != nil {
		return err
	}
	var s strings.Builder
	if err := t.Execute(&s, values); err != nil {
		return err
	}
	return os.WriteFile(to, []byte(s.String()), 0o644)
}

// storeImages scales the icon to the sizes the Start menu, taskbar and Store use.
func storeImages(dir string) error {
	f, err := os.Open("internal/ui/icon.png")
	if err != nil {
		return err
	}
	defer f.Close()
	icon, err := png.Decode(f)
	if err != nil {
		return err
	}
	sizes := map[string][2]int{ // canvas, icon
		"store.png": {50, 50}, "store.scale-200.png": {100, 100},
		"small.png": {44, 44}, "small.scale-200.png": {88, 88},
		"medium.png": {150, 100}, "medium.scale-200.png": {300, 200},
	}
	for _, n := range []int{16, 24, 32, 48, 256} { // the taskbar uses these, with no plate behind
		sizes[fmt.Sprintf("small.targetsize-%d_altform-unplated.png", n)] = [2]int{n, n}
	}
	for name, s := range sizes {
		dst := image.NewNRGBA(image.Rect(0, 0, s[0], s[0]))
		at := (s[0] - s[1]) / 2
		draw.CatmullRom.Scale(dst, image.Rect(at, at, at+s[1], at+s[1]), icon, icon.Bounds(), draw.Src, nil)
		w, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			return err
		}
		err = png.Encode(w, dst)
		if cerr := w.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return err
		}
	}
	return nil
}
