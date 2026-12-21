# Publishing to the Microsoft Store

## Once

1. Sign up as an **individual** developer: <https://developer.microsoft.com/microsoft-store/register>.
2. In Partner Center, choose Apps and games > New product > **MSIX or PWA app**,
   and reserve a name.
3. Open Product identity and copy these into `assets/store/identity.json`:
   - Package/Identity/Name -> `name`
   - Package/Identity/Publisher -> `publisher`
   - Package/Properties/PublisherDisplayName -> `publisherDisplayName`
   - the reserved name -> `displayName`

## Every release

1. Change `Version` in `internal/core/store.go` and push.
2. Download `bunshare-store` from the workflow run, and upload the `bunshare.msix` inside it.
   It isn't signed, because the Store signs it.
3. In Partner Center, open Bunshare, start an update, replace the package under
   Packages, fill in "What's new in this version" and submit. Windows then updates
   everyone's copy by itself.

The Store version is built with the `store` tag, which leaves the updater out.

## Listing

**Short description**

Share folders between your own devices, directly over your local network.

**Description**

Bunshare moves files between your own computers over your home network. Pick the
folders to share, pair your devices once, and they show up whenever they're on.

- Works directly between your devices: no account and no cloud
- Pair with a 6-digit code shown on both screens
- Choose for each folder which device can read it, or also add and delete files
- Drag files and folders straight onto the desktop or into Explorer
- Transfers retry after a bad connection, and every file is checked for damage
- Encrypted connections, only on your local network
- Sits in the tray and can start with Windows

You need Bunshare on both devices. Windows blocks it on networks set to Public,
so set your home network to Private.

**Search terms**: file sharing, file transfer, local network, LAN, share folder, home network

**Category**: Utilities & tools > File managers

**Privacy policy**: <https://github.com/KrantuZiru/burrow/blob/main/PRIVACY.md>

**Support**: <https://github.com/KrantuZiru/burrow/issues>

**Why it needs runFullTrust** (asked during submission)

Bunshare is a Win32 desktop app packaged as MSIX. It reads and writes the folders
the user chooses to share, shows a tray icon, and hands dragged files to Explorer.

**Notes for the reviewer**

Bunshare shares files between two PCs on the same local network, so testing a
transfer takes two PCs, both on a network set to Private. Open Bunshare on both. On
the first choose Allow pairing, on the second choose Pair, compare the codes and
confirm on both. Then add a folder under Shared folders and give the other device
access. No account or sign-in is needed. With one PC, the window, settings and
adding a shared folder still work.
