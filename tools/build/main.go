// Command build makes Bunshare for every platform switched on in platforms.json.
//
//	go run ./tools/build           build what is switched on and possible here
//	go run ./tools/build linux     build just this one (it must be switched on)
//	go run ./tools/build -matrix   print the list for GitHub Actions
package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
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
	{"windows", "windows-latest", needHost("windows", "Windows"), buildExe},
	{"store", "windows-latest", canStore, buildStore},
	{"linux", "ubuntu-22.04", needHost("linux", "Linux"), func(out string) error {
		return goBuild(filepath.Join(out, "burrow"), "-s -w")
	}},
	{"macos", "macos-latest", needHost("darwin", "a Mac"), buildMac},
	{"android", "ubuntu-22.04", func() string {
		if os.Getenv("ANDROID_NDK_HOME") == "" || os.Getenv("ANDROID_HOME") == "" {
			return "needs the Android SDK and NDK, with ANDROID_HOME and ANDROID_NDK_HOME set"
		}
		return ""
	}, func(out string) error {
		if err := run(nil, "go", "run", fyneTool, "package", "-os", "android/arm64", "-icon", "internal/ui/icon.png", "-name", "Bunshare", "-app-id", appID); err != nil {
			return err
		}
		return os.Rename("Bunshare.apk", filepath.Join(out, "Bunshare.apk"))
	}},
}

func buildExe(out string) error {
	const syso = "burrow_windows_amd64.syso" // the go tool links this in: icon and version
	if err := run(nil, "windres", "-i", "assets/burrow.rc", "-O", "coff", "-o", syso); err != nil {
		return err
	}
	defer os.Remove(syso)
	return goBuild(filepath.Join(out, "burrow.exe"), "-s -w -H=windowsgui")
}

// buildMac makes one Bunshare.app that runs on both Apple-chip and Intel Macs.
func buildMac(out string) error {
	version, err := appVersion()
	if err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "burrow-mac")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	const minMac = "12.0" // the oldest macOS the Go toolchain supports
	slices := []string{}
	for _, arch := range []string{"arm64", "amd64"} {
		clangArch := map[string]string{"arm64": "arm64", "amd64": "x86_64"}[arch]
		exe := filepath.Join(tmp, "burrow-"+arch)
		env := []string{"CGO_ENABLED=1", "GOOS=darwin", "GOARCH=" + arch,
			"CC=clang -arch " + clangArch, "MACOSX_DEPLOYMENT_TARGET=" + minMac,
			"CGO_CFLAGS=-mmacosx-version-min=" + minMac, "CGO_LDFLAGS=-mmacosx-version-min=" + minMac}
		if err := run(env, "go", "build", "-trimpath", "-ldflags", "-s -w", "-o", exe, "."); err != nil {
			return err
		}
		slices = append(slices, exe)
	}
	exe := filepath.Join(tmp, "Bunshare")
	if err := run(nil, "lipo", append([]string{"-create", "-output", exe}, slices...)...); err != nil {
		return err
	}
	app := filepath.Join(out, "Bunshare.app")
	os.RemoveAll(app)
	os.RemoveAll("Bunshare.app")
	if err := run(nil, "go", "run", fyneTool, "package", "-os", "darwin", "-executable", exe, "-icon", "internal/ui/icon.png",
		"-name", "Bunshare", "-app-id", appID, "-app-version", version, "-release"); err != nil {
		return err
	}
	if err := os.Rename("Bunshare.app", app); err != nil {
		return err
	}
	// macOS asks before an app may talk to other devices on the network; this is the reason it shows.
	plist := filepath.Join(app, "Contents", "Info.plist")
	if err := run(nil, "plutil", "-replace", "NSLocalNetworkUsageDescription", "-string",
		"Bunshare finds your other devices on this network and copies files to and from them.", plist); err != nil {
		return err
	}
	// The Info.plist changed after packaging, so seal the app again (no identity: ad hoc).
	return run(nil, "codesign", "--force", "--deep", "--sign", "-", app)
}

// appVersion reads the version from the Windows resource file, so there is one place to change it.
func appVersion() (string, error) {
	b, err := os.ReadFile("assets/burrow.rc")
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(b), "\n") {
		if i := strings.Index(line, `"FileVersion", "`); i >= 0 {
			v := line[i+len(`"FileVersion", "`):]
			if j := strings.Index(v, `"`); j > 0 {
				return v[:j], nil
			}
		}
	}
	return "", fmt.Errorf("assets/burrow.rc: no FileVersion")
}

func run(env []string, name string, args ...string) error {
	c := exec.Command(name, args...)
	var out bytes.Buffer
	both := io.MultiWriter(os.Stdout, &out)
	c.Stdout, c.Stderr, c.Env = both, both, append(os.Environ(), env...)
	err := c.Run()
	if err != nil && os.Getenv("GITHUB_ACTIONS") != "" {
		// An error note shows on the run page without signing in.
		lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(out.String(), "\r", "")), "\n")
		note := filepath.Base(name) + ": " + strings.Join(lines[max(0, len(lines)-12):], "\n")
		fmt.Println("::error::" + strings.NewReplacer("%", "%25", "\n", "%0A").Replace(note))
	}
	return err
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
			if os.Getenv("GITHUB_ACTIONS") != "" {
				fmt.Printf("::error::%s: %v\n", t.name, err)
			}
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
