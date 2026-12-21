// Bunshare shares folders between your own devices over the local network.
package main

import (
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"fyne.io/fyne/v2/app"

	"bunshare/internal/core"
	"bunshare/internal/platform"
	"bunshare/internal/ui"
)

func main() {
	hidden := flag.Bool("hidden", false, "start in the tray without opening the window")
	firewall := flag.Bool("setup-firewall", false, "add the Windows firewall rule, then exit (needs admin)")
	dataFlag := flag.String("data", "", "keep settings in this folder instead of the usual one")
	port := flag.Int("port", 0, "port to use the first time this settings folder is used")
	version := flag.Bool("version", false, "print the version, then exit")
	updated := flag.Bool("updated", false, "used after an update: wait for the previous version to quit")
	flag.Parse()

	if *version { // also how the updater checks that a new version runs here
		fmt.Println(core.Version)
		return
	}

	if *firewall {
		if err := platform.RunFirewallSetup(); err != nil {
			log.Fatal(err)
		}
		return
	}

	atSignIn := platform.StartedAtSignIn() // Windows only answers this early on

	a := app.NewWithID("io.github.krantuziru.bunshare")
	a.SetIcon(ui.Icon)

	data, downloads, name := folders(a.Storage().RootURI().Path())
	if d := platform.StoreDataDir(); d != "" {
		data = d
	}
	if *dataFlag != "" {
		data = *dataFlag
	}
	data, err := filepath.Abs(data)
	if err == nil && *dataFlag == "" {
		err = platform.MoveOldData(data)
	}
	if err == nil {
		err = os.MkdirAll(data, 0o700)
	}
	if err != nil {
		ui.Fatal(a, err)
		return
	}

	var show func()
	started := make(chan struct{})
	wait := time.Duration(0)
	if *updated {
		wait = 30 * time.Second
	}
	first, err := platform.SingleInstance(data, wait, func() { <-started; show() })
	if err != nil {
		ui.Fatal(a, err)
		return
	}
	if !first {
		return // the copy already running shows its window instead
	}

	logPath := filepath.Join(data, "bunshare.log")
	if fi, err := os.Stat(logPath); err == nil && fi.Size() > 1<<20 {
		os.Rename(logPath, logPath+".old")
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	if f, err := os.OpenFile(logPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600); err == nil {
		defer f.Close()
		logger.SetOutput(f)
	}

	node, err := core.New(core.Options{DataDir: data, Name: name, Port: *port, DownloadDir: downloads, Log: logger})
	if err != nil {
		ui.Fatal(a, err)
		return
	}
	ui.Run(a, node, *hidden || atSignIn, func(s func()) { show = s; close(started) })
	node.Stop()
}

func folders(appDir string) (data, downloads, name string) {
	name, _ = os.Hostname()
	if runtime.GOOS == "android" {
		return filepath.Join(appDir, "bunshare"), "/storage/emulated/0/Download/Bunshare", "Android"
	}
	data = filepath.Join(appDir, "bunshare")
	if c, err := os.UserConfigDir(); err == nil {
		data = filepath.Join(c, "Bunshare")
	}
	if home, err := os.UserHomeDir(); err == nil {
		downloads = filepath.Join(home, "Downloads", "Bunshare")
	}
	return data, downloads, name
}
