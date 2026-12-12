// Command build makes Burrow for every platform switched on in platforms.json.
//
//	go run ./tools/build           build what is switched on and possible here
//	go run ./tools/build linux     build just this one (it must be switched on)
//	go run ./tools/build -matrix   print the list for GitHub Actions
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
)

const (
	appID    = "io.github.krantuziru.burrow"
	fyneTool = "fyne.io/tools/cmd/fyne@v1.7.5"
)

type target struct {
	name   string
	runner string                  // GitHub Actions machine that can build it
	can    func() (missing string) // "" if this computer can build it
	build  func(out string) error
}

func needHost(goos, label string) func() string {
	return func() string {
		if runtime.GOOS != goos {
			return "the window toolkit can only be compiled on " + label + ". Run this there, or push to GitHub and let the workflow do it"
		}
		return needCC()
	}
}

func needCC() string {
	for _, cc := range []string{"gcc", "clang"} {
		if _, err := exec.LookPath(cc); err == nil {
			return ""
		}
	}
	return "no C compiler (gcc) found on the PATH"
}

var targets = []target{
	{"windows", "windows-latest", needHost("windows", "Windows"), func(out string) error {
		const syso = "burrow_windows_amd64.syso" // the go tool links this in: icon and version
		if err := run(nil, "windres", "-i", "assets/burrow.rc", "-O", "coff", "-o", syso); err != nil {
			return err
		}
		defer os.Remove(syso)
		return goBuild(filepath.Join(out, "burrow.exe"), "-s -w -H=windowsgui")
	}},
	{"linux", "ubuntu-22.04", needHost("linux", "Linux"), func(out string) error {
		return goBuild(filepath.Join(out, "burrow"), "-s -w")
	}},
	{"macos", "macos-latest", needHost("darwin", "a Mac"), func(out string) error {
		if err := run(nil, "go", "run", fyneTool, "package", "-os", "darwin", "-icon", "internal/ui/icon.png", "-name", "Burrow", "-app-id", appID, "-release"); err != nil {
			return err
		}
		os.RemoveAll(filepath.Join(out, "Burrow.app"))
		return os.Rename("Burrow.app", filepath.Join(out, "Burrow.app"))
	}},
	{"android", "ubuntu-22.04", func() string {
		if os.Getenv("ANDROID_NDK_HOME") == "" || os.Getenv("ANDROID_HOME") == "" {
			return "needs the Android SDK and NDK, with ANDROID_HOME and ANDROID_NDK_HOME set"
		}
		return ""
	}, func(out string) error {
		if err := run(nil, "go", "run", fyneTool, "package", "-os", "android/arm64", "-icon", "internal/ui/icon.png", "-name", "Burrow", "-app-id", appID); err != nil {
			return err
		}
		return os.Rename("Burrow.apk", filepath.Join(out, "Burrow.apk"))
	}},
}

func run(env []string, name string, args ...string) error {
	c := exec.Command(name, args...)
	c.Stdout, c.Stderr, c.Env = os.Stdout, os.Stderr, append(os.Environ(), env...)
	return c.Run()
}

func goBuild(out, ldflags string) error {
	return run([]string{"CGO_ENABLED=1"}, "go", "build", "-trimpath", "-ldflags", ldflags, "-o", out, ".")
}

func main() {
	if err := build(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "build:", err)
		os.Exit(1)
	}
}

func build(args []string) error {
	b, err := os.ReadFile("platforms.json")
	if err != nil {
		return fmt.Errorf("run this from the project folder: %w", err)
	}
	on := map[string]bool{}
	if err := json.Unmarshal(b, &on); err != nil {
		return fmt.Errorf("platforms.json: %w", err)
	}
	known := map[string]target{}
	for _, t := range targets {
		known[t.name] = t
	}
	for name := range on { // catch typos, which would otherwise silently turn a platform off
		if _, ok := known[name]; !ok {
			return fmt.Errorf("platforms.json: unknown platform %q", name)
		}
	}

	if len(args) == 1 && args[0] == "-matrix" {
		list := []map[string]string{}
		for _, t := range targets {
			if on[t.name] {
				list = append(list, map[string]string{"platform": t.name, "runner": t.runner})
			}
		}
		return json.NewEncoder(os.Stdout).Encode(map[string]any{"include": list})
	}
	for _, a := range args {
		if _, ok := known[a]; !ok {
			return fmt.Errorf("unknown platform %q", a)
		}
		if !on[a] {
			return fmt.Errorf("%s is switched off in platforms.json", a)
		}
	}

	var failed []string
	for _, t := range targets {
		if !on[t.name] || (len(args) > 0 && !strings.Contains(" "+strings.Join(args, " ")+" ", " "+t.name+" ")) {
			continue
		}
		if missing := t.can(); missing != "" {
			fmt.Printf("%-8s skipped: %s\n", t.name, missing)
			if len(args) > 0 {
				failed = append(failed, t.name)
			}
			continue
		}
		out := filepath.Join("dist", t.name)
		if err := os.MkdirAll(out, 0o755); err != nil {
			return err
		}
		fmt.Printf("%-8s building...\n", t.name)
		if err := t.build(out); err != nil {
			fmt.Printf("%-8s failed: %v\n", t.name, err)
			failed = append(failed, t.name)
			continue
		}
		fmt.Printf("%-8s done: %s\n", t.name, out)
	}
	if len(failed) > 0 {
		return fmt.Errorf("not built: %s", strings.Join(failed, ", "))
	}
	return nil
}
