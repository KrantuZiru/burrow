# Bunshare privacy policy

Last updated: 21 December 2026

Bunshare copies files directly between your own devices on your local network.
It has no accounts, no ads and no analytics, and its makers run no servers.
**Nothing about your files or devices is sent to the developer or to anyone else.**

## Checking for updates

The Microsoft Store version never does this, because the Store updates it.

Copies downloaded from GitHub ask GitHub for the newest version when they start and
once a day, and download it from there if you choose Update. The request says only
that it comes from Bunshare. As with any website, GitHub sees your IP address, and
[GitHub's privacy statement](https://docs.github.com/site-policy/privacy-policies/github-general-privacy-statement)
covers that. You can switch the daily check off in Settings.

## What stays on your device

Bunshare keeps these in its own settings folder:

- the name you gave the device, and a key that identifies it
- the names, IDs and last local network addresses of devices you paired
- which folders you share, and who may use them
- `bunshare.log`, a record of pairings, uploads, deletes and blocked requests

## What other devices can see

- **Any device on the same local network** can see that Bunshare is running, with
  the device's name, ID and port. That is how your devices find each other.
- **Devices you paired** can see the folders you gave them access to, and do
  what you allowed: read, or also add and delete. Those connections are encrypted.

Bunshare refuses connections from outside your local network.

## Deleting your data

Remove a paired device or shared folder in Bunshare at any time. Uninstalling the
Microsoft Store version removes its settings and log. For other copies, delete
the Bunshare settings folder. Files you downloaded, and the hidden `.bunshare-trash`
folders inside shared folders, stay until you delete them.

## Questions

Open an issue at <https://github.com/KrantuZiru/burrow/issues>.
Microsoft's own handling of Store downloads is covered by Microsoft's policy.
