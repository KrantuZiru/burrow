# Bunshare

Share folders between your own devices, directly over your local network. No
cloud, no accounts, no Windows file sharing.

It used to be called Burrow. The first run takes over that version's settings and
paired devices, and old and new copies work together.

## Download

Get it from [Releases](https://github.com/KrantuZiru/burrow/releases/latest).
The Windows file isn't signed, so Windows may warn about an unknown app:
choose **More info**, then **Run anyway**.

On Linux: `tar xzf bunshare-linux.tar.gz`, then `./bunshare`.

On a Mac (macOS 12 or newer, Apple chip or Intel): open `bunshare-macos.tar.gz`
and move **Bunshare** to Applications. It isn't signed by Apple, so the first time,
open it, then go to System Settings, **Privacy & Security**, and choose
**Open Anyway**. When asked, allow it to find devices on your local network.

## Using it

1. Run Bunshare on two devices. The first run asks for a name, and on Windows
   for admin permission once, to add a firewall rule.
2. On one, click **Allow pairing**. On the other, click **Pair** next to its
   name. Check that both show the same code and confirm on both.
3. Under **Shared folders**, add a folder and choose what each device may do
   with it. Until you choose, the answer is nothing.

On Windows you can drag files and folders from a device's list onto the desktop,
an Explorer folder or another program. Tick several to drag them together.

On Windows the firewall only lets Bunshare in at the place it was allowed. If you move
the program, a bar says so; click **Allow** there.

Closing the window leaves Bunshare in the tray. Starting it again reopens it.
**Run on startup** is in Settings and in the tray menu. It starts the copy you
switched it on from, so put Bunshare where you want to keep it first.

## Updates

The Windows and Linux downloads look for a new version once a day and show a bar when
there is one. **Update** downloads it, checks its signature, replaces the program and
restarts it. On a Mac the bar opens the download page. The daily check can be switched
off in Settings. The Microsoft Store version has no updater, because the Store updates
it. Versions before 1.2.0 have to be replaced by hand once.

## Choosing platforms

`platforms.json` says what gets built:

```json
{ "windows": true, "store": true, "linux": true, "macos": true, "android": false }
```

Run `build.cmd` (Windows) or `go run ./tools/build`. Results go to `dist/`.

| Platform | Where it can be built | State |
|---|---|---|
| Windows | Windows with Go and gcc | built and tested |
| Microsoft Store | Windows with Go, gcc and the Windows SDK, or the GitHub workflow | not published yet; see [docs/microsoft-store.md](docs/microsoft-store.md) |
| Linux | Linux, or the GitHub workflow | built and core tests pass on GitHub; the app itself not tried yet |
| macOS | a Mac, or the GitHub workflow | one app for Apple-chip and Intel Macs, built on GitHub; not run on a Mac yet |
| Android | anywhere with the SDK and NDK, or the workflow | experimental, not built or run yet; can't share whole folders from the phone |

Linux needs: `gcc libgl1-mesa-dev xorg-dev libxkbcommon-dev libwayland-dev`.
The GitHub workflow reads the same file, so the switches work there too.

## Security

- **Finding devices** (UDP 47801) reveals only a name, an ID and a port, and is
  never trusted. Share names are only told to devices that have access.
- **Identity** is an Ed25519 key made on first run. Windows encrypts it for your
  user account. On other systems it is a file only your user can read.
- **Pairing** compares a 6-digit code on both screens. Each side commits to its
  random numbers before seeing the other's, so someone in the middle can't
  search for a matching code. It only works for 5 minutes after you allow it,
  for at most 5 attempts.
- **Connections** (TCP 47800) use TLS 1.3 with both keys checked. If a device's
  key isn't the one you paired with, the connection is refused.
- **Access** is per folder and per device. Removing it stops transfers that are
  already running.
- **Folder escapes** are blocked twice: names are checked, and files are opened
  through Go's `os.Root`, which won't follow links out of the folder.
- **Received files** are checksummed, never replace an existing file, and are
  never opened. Remote deletes move to a hidden `.bunshare-trash` folder in the
  share. Nothing empties it automatically.
- **Updates** have to be signed with a key that is only on the developer's PC, not
  on GitHub, so someone who takes over the GitHub account can't send you a program.
- Connections from internet addresses are dropped.

It can't protect you from one of your own paired devices being hacked: it could
do whatever you allowed it to do. Give "add and delete" access sparingly.

`bunshare.log`, in the settings folder, records pairings, uploads, deletes and
blocked requests.

See also the [privacy policy](PRIVACY.md).

## Making a release

1. Change `Version` in `internal/core/store.go`, push, and wait for the build to pass.
2. Push a tag such as `v1.2.0`. The workflow publishes the release.
3. Run `go run ./tools/release sign 1.2.0` on the PC with the signing key, then commit
   and push `update.signed`. Only now do existing copies see the new version.

The key is `bunshare-signing-key/update.key` in the developer's user folder. Never
commit it. If it is lost, existing copies can't be updated from inside the app.

## Credits

Art by Arctus (the picture in Settings) and Lilith (the empty screens).

## Tests

`go test ./...` runs real devices against each other on loopback, including
hostile ones. `mitm_test.go` puts an attacker between two devices who reads,
changes, replays and impersonates. Set `BUNSHARE_STRESS=1` for the heavy tests
(they need about 12 GB of disk space), and use
`go test -run xxx -bench Speed ./internal/core` to measure speed.
