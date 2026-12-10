# homebackup

Self-hosted replacement for Google Drive, Google Photos, and iCloud. It runs on
your own Mac mini, Raspberry Pi, or PC, and comes with iPhone and Mac apps.

- **Backs up your clouds:** Google Drive (read-only mirror), Google Photos
  (from Takeout), and your iPhone's photo library, including iCloud Photos.
- **My Files:** a writable drive that lives on your server. It shows up in
  Finder and in the iPhone Files app, like iCloud Drive.
- **Drive-like history:** previous versions are kept, and deleted files go to
  a trash for a while.
- **Plain files on disk:** your backup is browsable without this software.
- **One Go binary with no dependencies:** runs on macOS, Linux (including
  Raspberry Pi), and Windows.
- **Private by design:** HTTPS with a pinned key, devices paired with a
  6-digit code, and everything stays in your home.
- **Manage it from a browser:** a dashboard on the server shows storage,
  backups, devices, photos, trash and history, recent activity, and hands
  out pairing codes for new devices.
- **Your own photo library:** one timeline of every picture from every
  source, a full-window viewer, and similar shots taken moments apart shown
  as one stack.
- **Find photos by describing them:** with a model server of your own on
  the home network, every photo and video gets a caption and tags, and you
  search in plain language ("kids at the beach", "receipt").
- **Places and people:** pictures are sorted by country and town and drawn
  on a world map that works offline; faces are grouped into people that you
  name, and a Summary page shows the library in numbers.
- **Share albums:** send a view-only link to pictures you pick, limited by
  end date, PIN, or e-mail address.

Status: early (v0.3.1). Keep your cloud accounts while you try it. What
changed in each version is in the
[release notes](https://github.com/LeoHChen/homebackup/releases).

## Contents

1. [How it fits together](#how-it-fits-together)
2. [Install the server](#install-the-server)
3. [Configure](#configure)
4. [Run it as a service](#run-it-as-a-service)
5. [Open it to your home network](#open-it-to-your-home-network)
6. [Manage it from a browser](#manage-it-from-a-browser)
7. [Install the apps and pair them](#install-the-apps-and-pair-them)
8. [Back up Google Drive](#google-drive-setup)
9. [Import Google Photos](#google-photos-import-takeout)
10. [Search photos by description](#search-photos-by-description):
    [timeline](#the-photos-timeline), [places and the map](#places-and-the-map),
    [people](#people), [summary](#summary)
11. [Share albums](#share-albums) and
    [reaching the server from the internet](#reach-the-server-from-the-internet-cloudflare-tunnel-and-access)
12. [Update, roll back, uninstall](#update-roll-back-uninstall)
13. [Troubleshooting](#troubleshooting)
14. [Build from source](#build-from-source)
15. [API](#api)

## How it fits together

```
 iPhone app ─┐                        ┌─ Google Drive (read-only mirror)
 Mac app ────┼── HTTPS (home network) ── homebackupd ─┼─ Google Photos (Takeout import)
 Files/Finder┤                        └─ /backup drive: plain files + history
 Web browser ┘  (dashboard at https://<server>:8420/)
```

`homebackupd` is the server. It keeps everything under one folder, the
**root**, usually on an external drive:

```
<root>/data/<source>/...     your files, as plain files
<root>/versions/...          previous versions
<root>/trash/...             deleted files (kept for trashDays)
<root>/state/                catalog database, TLS key, thumbnails, tokens
```

## Install the server

Download the archive for your server from the
[latest release](https://github.com/LeoHChen/homebackup/releases/latest):

| Server | Archive |
|---|---|
| Mac with Apple silicon | `homebackupd-<version>-darwin-arm64.tar.gz` |
| Intel Mac | `homebackupd-<version>-darwin-amd64.tar.gz` |
| Raspberry Pi 4/5 (64-bit OS) | `homebackupd-<version>-linux-arm64.tar.gz` |
| Linux PC | `homebackupd-<version>-linux-amd64.tar.gz` |
| Windows PC | `homebackupd-<version>-windows-amd64.zip` |

For example, on a Mac with Apple silicon:

```sh
V=v0.3.1
curl -LO https://github.com/LeoHChen/homebackup/releases/download/$V/homebackupd-$V-darwin-arm64.tar.gz
curl -LO https://github.com/LeoHChen/homebackup/releases/download/$V/SHA256SUMS
shasum -a 256 -c SHA256SUMS --ignore-missing
tar xzf homebackupd-$V-darwin-arm64.tar.gz
mkdir -p ~/homebackup/bin
cp homebackupd-$V-darwin-arm64/homebackupd ~/homebackup/bin/
~/homebackup/bin/homebackupd -version
```

Each archive holds the server, this README, an example configuration, the
service file for its system, a `faces` folder with the optional
[face service](#people), and a `pictures` folder with the optional
[picture service](#search-by-how-pictures-look).

If you download with a browser on macOS, Gatekeeper may block the binary.
Clear the download flag with
`xattr -d com.apple.quarantine ~/homebackup/bin/homebackupd`. Downloads made
with `curl` are not flagged.

Optional tools for HEIC, RAW, and video thumbnails:
- macOS has `sips` and `qlmanage` built in; add `brew install ffmpeg` for
  better video thumbnails.
- Linux: `sudo apt install ffmpeg libheif-examples`.

## Configure

Copy `homebackup.example.json` from the archive to
`~/homebackup/homebackup.json` (on Linux, `/etc/homebackup/homebackup.json`)
and edit it:

```json
{
  "listen": ":8420",
  "tls": { "mode": "auto" },
  "root": "/Volumes/Backup/homebackup",
  "retention": { "trashDays": 30, "versionDays": 30, "maxVersions": 100 },
  "sources": [
    { "id": "gdrive", "type": "gdrive", "schedule": "1h",
      "options": { "credentials": "/Users/me/.config/homebackup/google-oauth-client.json" } },
    { "id": "gphotos", "type": "gphotos-takeout", "schedule": "24h",
      "options": { "inbox": "/Volumes/Backup/takeout-inbox" } },
    { "id": "iphone", "type": "device-upload" },
    { "id": "files", "type": "drive" }
  ]
}
```

| Setting | Meaning |
|---|---|
| `listen` | `127.0.0.1:8420` for this computer only; `:8420` for your home network (turns on HTTPS and discovery) |
| `root` | Backup folder. It must exist, which protects you if the drive is unplugged. |
| `retention` | Days to keep trash and old versions. Versions are deleted only when they are older than `versionDays` and more than `maxVersions` exist. |
| `gdrive` | Google Drive mirror (read-only); see [Google Drive setup](#google-drive-setup) |
| `gphotos-takeout` | Google Photos import from Takeout zips placed in `inbox` |
| `device-upload` | Photos backed up by the iPhone app |
| `drive` | **My Files**: the writable drive shown in Finder and Files |
| `search` | Optional. Photo search with your own model server; see [Search photos by description](#search-photos-by-description) |
| `sharing` | Optional. The public address for share links, and Cloudflare Access for invite-only albums; see [Share albums](#share-albums) |
| `map` | Optional. A tile server for the map's background; see [Places and the map](#places-and-the-map). Without it the map is drawn from data inside the server. |

A phone's backup and a Takeout import do not store a photo the server
already holds in **My Files**, in a phone's backup, or in a Takeout import
(the same bytes, whatever the name). To store such copies anyway, give the
source `"options": { "copies": "keep" }`.

Remove sources you don't use. Create the root folder first, then do a test run:

```sh
mkdir -p /Volumes/Backup/homebackup
~/homebackup/bin/homebackupd -config ~/homebackup/homebackup.json
# Ctrl-C to stop
```

## Run it as a service

### macOS (LaunchAgent)

The archive includes `com.homebackup.homebackupd.plist`:

```sh
sed "s|HOME_DIR|$HOME|g" com.homebackup.homebackupd.plist \
  > ~/Library/LaunchAgents/com.homebackup.homebackupd.plist
launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.homebackup.homebackupd.plist
tail -f ~/Library/Logs/homebackupd.log
```

The service starts at login and restarts if it stops. If the backup drive is
not mounted, the server waits and retries every minute. It never writes to the
internal disk by mistake. If the Mac should run without anyone logged in,
turn on automatic login for that user.

### Linux / Raspberry Pi (systemd)

The archive includes `homebackupd.service`; its header lists the install
commands (create a `homebackup` user, copy the binary to `/usr/local/bin`,
config to `/etc/homebackup/`, then `systemctl enable --now homebackupd`).
Logs: `journalctl -u homebackupd -f`.

### Windows

Run `homebackupd.exe -config homebackup.json` in a terminal. To start it at
boot, use Task Scheduler ("At startup", "Run whether user is logged on or
not").

## Open it to your home network

With `"listen": ":8420"`:

- HTTPS is turned on with a self-signed certificate, created on first start
  in `<root>/state/tls/`.
- The server advertises itself over Bonjour (`_homebackup._tcp`), so the apps
  find it without an address.
- The log prints the **server key**, for example `7F3C 09D2 5B8E A41F`. Apps
  show the key they see when pairing; check that the two match.
- On macOS, allow incoming connections when the firewall asks.

Check from another computer on the network:

```sh
curl -k https://<server-name>.local:8420/api/v1/health
# {"certFingerprint":"7f3c09d2...","status":"ok","version":"v0.3.1"}
```

To use another certificate (for example from `tailscale cert`), set
`"tls": {"mode": "files", "certFile": "...", "keyFile": "..."}`. Set
`"bonjour": false` to turn off discovery.

## Manage it from a browser

Open the server's address in a browser on your home network, for example
`https://macmini.local:8420/`. The server log prints this URL at startup.
Use the appearance control in the navigation menu to choose **Light**, **Dark**,
or **System**. System follows your device. The browser remembers your choice
for the dashboard, sign-in screen, and shared albums on that server address.

The dashboard shows:

- **Overview:** free space on the backup drive, each backup with its size,
  last sync and any error, and a getting-started checklist.
- **Files:** browse every backup, download files, see and restore previous
  versions, and bring files back from the trash. My Files can be changed
  here too: upload, new folders, rename, delete.
- **Photos:** every photo and video on the server as one timeline, newest
  first, whichever backup it is in. **Favorites** includes stars imported from
  Google Takeout and pictures you star in the viewer. Choose **Archive** beside
  the star to take a picture off the timeline. It stays in search and albums.
  Choose **Restore** in the viewer to bring it back to the timeline.
  Use **Select** in any of these views to edit several pictures at once.
  See [The Photos timeline](#the-photos-timeline).
- **Albums** groups photos and videos you pick and shows albums from Google
  Takeout. Open **Albums → New album**, or choose **Select → Add to album**
  in a photo grid. You can rename a manual album or remove pictures from it.
  The catalog keeps membership by content hash, so moving a file or rebuilding
  the photo index preserves your albums. Imported albums with the same name
  appear together. Choose **Automatic album** to match a person name, place,
  tag, or inclusive date range. Membership follows the current library. Person
  rules match names from Google Takeout and named face groups. Use **Edit rule**
  to update the name if you rename a person.
- **Search:** the box at the top of the menu finds photos and videos by
  what is in them, once [search is set up](#search-photos-by-description).
  Ask in a sentence: "videos from our trip last summer", "the latest
  pictures of the dog".
  Add an explicit exclusion such as “umbrellas without people” to filter visual
  subjects using captions, tags and available face detections. **Show more**
  continues the same ranked list. Rate results **Good match** or **Poor match**.
  **Poor match** immediately hides the photo for those search words in every sort order.
  Open **Hidden for this search** to undo a vote or add a reason. Good matches
  move up the next time you search those words by relevance. **Export feedback**
  downloads your private judgments for local evaluation.
- **One tile per moment:** several similar shots taken within a minute
  show as one picture with a **+2**; click it to see the others. In folders
  the video half of a Live Photo and edit files are folded into their
  photo. A switch above the grid shows every file again.
- **Shared:** send someone a short link to a view-only album of pictures
  you picked; see [Share albums](#share-albums).
- **Explore:** what is in your library at a glance: a word cloud of the
  most common tags, and groups such as People, Places, Food, and Animals
  with a cover picture for each tag. Click a word or a tile to see every
  picture with that tag.
- **Devices:** every paired phone, Mac, and browser, with **Add a device**
  to get a pairing code, and **Revoke** to sign one out.
- **Activity:** the most recent server log lines.
- **Settings:** what the server is configured to do, and how to change it.

The browser warns that the connection is not private, because the server
uses its own key instead of a public certificate. Continue, then compare
the **server key** on the sign-in page with the one printed by
`homebackupd pair` or shown by a paired HomeBackup app. If they match, you
reached your server. Pair the browser with a code like any other device.

## Install the apps and pair them

### Pairing (all apps)

The first device needs a code from the server itself:

```sh
~/homebackup/bin/homebackupd -config ~/homebackup/homebackup.json pair
# Pairing code: 482 913 (valid for 10 minutes)
# Server key:   7F3C 09D2 5B8E A41F
```

After that, any paired device can hand out codes for the next one: in the
Mac app, **Pair another device…**; in the dashboard, **Devices → Add a
device**. In the new device, pick your server, check that it shows the same
server key, and enter the code. Each device gets its own token; revoke one
from the dashboard's Devices page (or `DELETE /api/v1/devices/{id}`).

### Mac app (menu bar + Finder)

The Mac app shows each source in Finder's sidebar. **My Files** is writable.
The Google backups are read-only.

For a step-by-step install on another Mac, including checks you can hand to
an assistant, see [docs/mac-client-setup.md](docs/mac-client-setup.md).

- **Download:** `HomeBackup-<version>-macOS.zip` from the
  [latest release](https://github.com/LeoHChen/homebackup/releases/latest).
  The Mac app has not changed since 0.2.0, so the file keeps that number.
  Unzip it, move **HomeBackup** to Applications, and open it. The icon
  appears in the menu bar.
- **Build from source:** this needs Xcode 16 or newer and an Apple developer
  account.

  ```sh
  brew install xcodegen
  git clone https://github.com/LeoHChen/homebackup.git && cd homebackup/apple
  echo 'DEVELOPMENT_TEAM = <your Team ID>' > Local.xcconfig
  xcodegen generate
  xcodebuild -project HomeBackup.xcodeproj -scheme HomeBackupMac \
    -destination 'platform=macOS' -configuration Release -derivedDataPath build \
    -allowProvisioningUpdates -allowProvisioningDeviceRegistration build
  ditto build/Build/Products/Release/HomeBackup.app /Applications/HomeBackup.app
  open /Applications/HomeBackup.app
  ```

  If the first build fails with "Build input file cannot be found" for a
  `.provisionprofile`, run it again. Xcode was still downloading the profile.

Then click the menu bar icon, choose **Connect to your home server…**, and
pair. The menu shows the server, its key, free space on the backup drive,
and each backup's state, and offers **Pair another device…** and **Open
dashboard**.

macOS may keep new File Provider extensions turned off until you allow them.
If Finder says *HomeBackup does not have permission*, or the locations never
appear, the menu shows **Finder can't show your files yet** with an **Open
System Settings…** button; turn on HomeBackup under **File Providers**
(macOS 15 and later: General → Login Items & Extensions; macOS 14: Privacy &
Security → Extensions). Finder catches up within a minute.

### iPhone and iPad app

The app has four parts:
- **Photos:** everything on the server, newest first.
- **Backup:** automatic backup of the photo library. Originals are
  downloaded from iCloud Photos when needed. A run starts when the app
  opens, a few seconds after a new photo appears while the app is awake,
  and from time to time in the background when iOS allows it.
- **Free up space** (in Settings): removes photos from the phone that are
  safely on the server; see below.
- **Files:** browse every source.
- **Files app:** each source appears as a location in the Files app.

Until it is on TestFlight, install it with Xcode:

1. Connect the iPhone to the Mac with a cable and trust the computer.
2. Run `cd homebackup/apple && xcodegen generate`, then
   `open HomeBackup.xcodeproj`.
3. Select the **HomeBackup** scheme and your iPhone, then click **Run**. Xcode
   registers the phone in your developer account.
4. Open the app, choose your server, check the key, and enter the code.
5. In **Settings**, turn on **Back up this device's photos** and allow access
   to Photos.

**What a backup run does.** The phone first asks the server which photos it
already has, going by file name, size, and capture time. That settles, in
seconds and without downloading anything, a library you copied to the
server from a computer earlier. The remaining photos are fetched (from
iCloud if they are not on the phone), fingerprinted with SHA-256, and
uploaded; a photo whose fingerprint the server already holds is not sent.
Only originals are backed up, not edits, albums, or favorites.

**Free up space.** *Settings → Free up space on this iPhone* lists the
photos that can go: those whose originals this phone fingerprinted itself
and whose fingerprints the server holds at that moment, in a place that
keeps its files, with the file on its disk at full size. Photos that were
only matched by name, edited photos, and (unless you say otherwise)
favorites and recent photos stay. The server is asked again right before
deleting, iOS asks you to confirm, and the photos stay in Recently Deleted
for 30 days. With iCloud Photos on, removing a photo from the phone
removes it from iCloud and your other Apple devices too: the copy on your
home server is then the one you have. This screen has been built and
unit-tested but not yet tried on a phone; start with a few photos.

## Google Drive setup

1. In the [Google Cloud Console](https://console.cloud.google.com/), create a
   project and enable the **Google Drive API**.
2. Configure the **OAuth consent screen** (External) and add your Google
   account as a test user.
3. Under **Credentials**, create an **OAuth client ID** of type **Desktop app**
   and download the JSON file. Keep it private.
4. Point `options.credentials` of the `gdrive` source at that file, then sign in once:

   ```sh
   ./bin/homebackupd-darwin-arm64 -config homebackup.json auth gdrive
   ```

   The token is saved (mode 0600) in `<root>/state/gdrive-token.json` and
   refreshed automatically. Access is read-only (`drive.readonly`).

Google Docs, Sheets, Slides, and Drawings are saved as `.docx`, `.xlsx`,
`.pptx`, and `.pdf`. Forms, Sites, and shortcuts are skipped. Files larger than
Google's 10 MB export limit are skipped with a warning.

## Google Photos import (Takeout)

Google's Photos API no longer lets apps read your existing library, so the
history comes from [Google Takeout](https://takeout.google.com/):

1. Select only **Google Photos**, choose **.zip** and the largest file size.
2. Put every downloaded part (`takeout-...-001.zip`, `-002.zip`, ...) in the
   `inbox` folder of the `gphotos-takeout` source. Extracted folders work too.
3. Run a sync (`POST /api/v1/sources/gphotos/sync`) or wait for the schedule.

Photos are stored as `<year>/<month>/<name>` using the capture time from the
Takeout metadata, with the file date set to the capture time. Photos repeated
in albums, and photos already imported from an earlier Takeout, are stored
once. Imported archives are remembered; you can delete them afterwards.

What Google Photos knows beyond the file comes along: the **description**
you wrote, the **place** (also one you set by hand), the **albums**, the
**people** you named, and whether it is a favorite. The viewer shows them,
the place puts the picture on the map, and the description is searched.
Pictures in Google's trash are left out.

A picture the server already holds (the same bytes, for example the
original that also came from your phone or computer) is not stored a
second time; what Google Photos knew about it is attached to the copy that
is there. Google's "Storage saver" quality recompresses photos, so those
differ from your originals and are stored; in the timeline such a pair
usually shows as one stack.

For several Google accounts, use one source and one inbox per account:

```json
{ "id": "gphotos-anna", "type": "gphotos-takeout", "schedule": "24h", "options": { "inbox": "/Volumes/Backup/takeout-anna" } },
{ "id": "gphotos-ben",  "type": "gphotos-takeout", "schedule": "24h", "options": { "inbox": "/Volumes/Backup/takeout-ben" } }
```

## Search photos by description

The server can describe every photo and video with a vision model, so you
can find them in plain language: "kids at the beach", "birthday cake",
"screenshot of a boarding pass". The models run on a computer of yours;
nothing is sent to a cloud service.

You need a model server on the home network that speaks the OpenAI API:
[LM Studio](https://lmstudio.ai), [Ollama](https://ollama.com), llama.cpp,
or vLLM. Load one model that accepts images and one embedding model, then
add this to `homebackup.json` and restart the server:

```json
"search": {
  "endpoint": "http://192.168.1.20:1234/v1",
  "visionModel": "qwen/qwen3.6-35b-a3b",
  "embedModel": "text-embedding-nomic-embed-text-v1.5"
}
```

| Setting | Meaning |
|---|---|
| `endpoint` | The model server's API address. LM Studio: port 1234. Ollama: `http://<host>:11434/v1`. |
| `visionModel` | A model that accepts images. It writes a caption, tags, and any legible text for each picture. |
| `embedModel` | A text embedding model. It makes the descriptions searchable by meaning. |
| `apiKey` | Optional, if the model server asks for one. |
| `workers` | How many pictures are described at once (default 2). More only helps if the model server works on requests in parallel. |
| `pictures` | Optional: the address of the [picture service](#search-by-how-pictures-look), such as `http://127.0.0.1:8423`. |

### Search by how pictures look

A caption holds what the vision model thought worth saying. With the
optional picture service the server also compares a search with the
pictures themselves: a picture model (SigLIP 2) turns every photo into a
list of numbers, and the words of a search into numbers of the same kind.
How close they are is added to the caption's score, so "view above the
clouds" also finds the photo whose caption only says "a mountain landscape".

Install the service from the `pictures` folder of the release archive or
[tools/pictures](tools/pictures/README.md) of the repository (Python and a
4.5 GB model, best with a GPU), then add its address to the `search`
section and restart `homebackupd`:

```json
"search": { "...": "...", "pictures": "http://127.0.0.1:8423" }
```

The server sends the preview of every described picture to the service in
the background, newest first, and searches use them once fifty or more are
done. This runs alongside the describing, so a long first pass does not hold
it up. On 3,000 photos of a real library, with 30 searches judged by a
vision model, the right photos among the first ten went from 80% to 82%,
and among the first five from 88% to 91%. Without the service, or while it
is away, search works from the captions alone.

### Model usage

In **Search**, open **Model response & tokens** to inspect the quick search and
any refined search. Each call shows its model, elapsed time, token counts and
assistant reply or embedding preview. **Search → Model usage** shows cumulative
totals by operation and the 20 most recent responses each for search and photo
indexing. Counts start with the first recorded call and survive server restarts.

Some embedding servers return zero tokens for nonempty input. HomeBackup shows
a separate estimate of one token per four input characters, rounded up for each
text and including its model prefix. The reported total uses provider counts.
The history keeps up to 4 KiB of each assistant reply or six values from the
first embedding vector.

### The Photos timeline

With the `search` section in place, **Photos** shows the whole library by
date, like the photo app on a phone:

- **One list.** Every photo and video in every backup, once each, however
  many copies there are. The video half of a Live Photo goes with its
  photo; similar shots show as one tile with a count.
- **Real dates.** The capture time comes from the file itself (EXIF in
  JPEG, HEIC, PNG, and DNG; the headers of MOV and MP4). A file without one
  (saved from a message, exported by an app) gets the date in its name,
  else the date of the shots numbered next to it, else the month of its
  dated folder. Only when none of that exists is it shown by when it was
  added, and the viewer says so.
- **Scroll or jump.** Months load as they come into view; the years down
  the right edge jump straight to one.
- **The viewer.** Click a picture for the full window: arrow keys or a
  swipe for next and previous, videos and Live Photos play in place, and
  **Info** shows the date, camera, size, place, caption, and tags.

Dates, places, and cameras are read by the server itself, without the
model server; a picture shows up in the timeline within a minute of
arriving, described or not.

### Places and the map

Most phone photos record where they were taken. The server turns those
coordinates into a town, region, and country with a list of the world's
towns that is built into the program; nothing is looked up anywhere.

- **Explore → Places** shows the towns you have the most pictures from,
  then every country and region. Click one for its pictures.
- **Map** shows the whole library on a map of the world. Pictures taken
  near each other are one circle with a count; zoom in and it splits.
  Click a circle to see its pictures beside the map.
- **Map → Places** shows where you have been instead: the countries you
  have pictures from are coloured in, and every town is a dot, the larger
  the more pictures. Zoom and drag as on any map; click a dot for the
  town's pictures.
- The viewer's **Info** names the place and links to both.
- **Search** understands places: `kyoto`, `beach in hawaii`,
  `photos from japan in 2019`. A place limits the search to pictures taken
  there (within 15 to 40 km of a town, depending on its size). A picture
  without coordinates still counts when its description names the place.
  A name is read as a place only when your library has pictures from
  there; otherwise it is a word to look for.

The map needs no internet: it draws country outlines, state borders,
lakes, and town names from data inside the server. That is enough to see
where pictures are from, but it has no streets. For a street map, name a
tile server:

```json
"map": {
  "tiles": "https://tile.openstreetmap.org/{z}/{x}/{y}.png",
  "attribution": "© OpenStreetMap contributors"
}
```

Then your browser fetches map images from that server, which sees which
parts of the world you look at and, usually, the address of your
dashboard; it never sees a photo. Check the tile server's usage policy.

Far from any town (a desert, a mountain range) a picture gets only its
country; on the open sea, nothing. The nearest town is sometimes a suburb
or a ward of the city you would name; search reaches across those.

**Pictures that do not say where they were taken** (a camera without a
receiver, a picture that came through a chat) get a place by a guess, in
two ways, and the viewer says which:

- **From the pictures around them.** A camera's picture taken within 15
  minutes of a phone's picture was taken where the phone was; so was one
  taken between two phone pictures, up to three hours from each, that
  were themselves taken within 25 km of each other. No model is involved.
  Screenshots and saved pictures are left out: they were not "taken"
  where the phone happened to be.
- **From the picture itself.** The vision model is shown each remaining
  photo and asked where it was taken, together with where your other
  pictures of that day were. It must name what it recognises (a landmark,
  a sign), or say that the picture fits the day's places, or say that it
  cannot tell, which is what it answers for most pictures. This runs in
  the background after the descriptions.

A model names the wrong place now and then (in one test on a real
library, for 16 of 100 places it named), mostly a place the owner has
never been. So its answer puts a picture on the map only where your
library agrees: other pictures of those days were taken there, or at
least three pictures were taken within 80 km at any time. That left 7
wrong in 100 in the same test. Any other answer is shown in the viewer as
an idea ("Perhaps Lisbon, Portugal") and used for nothing else.

To see how well your model does, run
`homebackupd -config <file> place-check 300`: it shows the model 300
pictures that do record their place, tells it nothing, and compares.
`"guessPlaces": false` in the `search` section turns the model's part off.

### People

With a face service running beside it, the server finds the faces in your
pictures and groups them into people, the way a phone's photo app does.
You say who they are.

**Set it up** once: install the small face service (Python and two model
files, about 190 MB; the models are licensed for non-commercial use). It
is in the `faces` folder of the release archive and in
[tools/faces](tools/faces/README.md) of the repository, with its own
instructions. Then add its address to the `search` section and restart
`homebackupd`:

```json
"search": { "...": "...", "faces": "http://127.0.0.1:8421" }
```

The server then sends every photo's preview to the service, in the
background, newest first, alongside the describing. On an Apple M4 that is about ten pictures a
second. Screenshots and documents are left out.

**People** in the dashboard shows who was found:

- **Who is this?** asks about one person at a time, the one in the most
  pictures first, with a few of their faces. Type a name, or *Skip*, or
  *Nobody I know* to hide someone. A name you have used before puts the
  two groups together.
- Click a person for all their pictures. There you can rename them,
  **merge** them with another group, choose **Review faces** to take out
  faces that are somebody else's, or hide them.
- **The same person?** One person often comes out as several groups: a
  child at two and at eight, with and without glasses. Where two groups
  look alike the page asks, and *Yes* merges them. *No* is remembered.
- The viewer's **Info** shows the faces in a picture; click one to see
  that person, or to name a face that belongs to nobody yet.
- **Search** understands the names you gave: `anna at the beach`,
  `photos of anna and ben`.

How the grouping works, and what it will not do: a face joins the person
whose faces it is most like, and three faces that are alike start a new
person. A face on its own stays on its own; most of those are passers-by.
Small or turned faces only ever join a person, they never start one, and
what is barely a face (a blur, the back of a head) is left alone. One
person is not twice in a picture, so two groups that share a picture are
never merged, however alike they look: that keeps brothers and sisters
apart.
Nothing you did is undone by later grouping: a face you took out stays
out, and two people with different names are never merged. Names, faces,
and groups are kept in the index beside your files (`state/search.db`),
and are part of nothing that leaves home.

### Summary

**Summary** is the library in numbers: how many pictures, over how many
years, in how many countries; pictures per year and month; the days of
the week and hours you take them; the places and people with the most;
the things the pictures show; cameras; the busiest days and the longest
run of days in a row. Most of it is clickable and opens the pictures
behind the number.

### Ask in your own words

A search of three words or more is first read by the vision model, which
works out what you mean:

| You type | It looks for |
|---|---|
| `kids playing in the snow last winter` | "kids playing in the snow", "children sledding in winter" · December to February |
| `my latest videos` | videos, newest first |
| `receipts from costco in 2025` | "Costco receipt" · documents first · 2025 |
| `the first photos I took with the nikon` | everything from that camera, oldest first |
| `what we ate in lisbon` | "a meal on a restaurant table", "street food" · taken in Lisbon |

The line under the search box shows what it understood, and the order can
be changed there (best match, newest, oldest). When a request depends on
something the library cannot know, such as a person's name, it shows its
best guess and asks a question back, with suggestions to click.

Results come in two steps: at once by the words as typed, then, a few
seconds later, by what the model understood. One or two words ("yosemite",
"birthday cake") are searched as they are. Years, months, seasons, "last
week", "videos", "newest", camera names, and places ("in lisbon", or just
"lisbon") are also understood without the model, so they work while it is
off.

To check that searches still find what they should after changing a model,
keep a file of requests and expected pictures and run
`homebackupd -config <file> search-check checks.json`:

```json
[
  {"q": "yosemite", "every": "yosemite", "min": 20},
  {"q": "boarding pass", "want": ["Photos/2024/2024-05/IMG_0042.PNG"], "top": 5}
]
```

`want` and `not` list files that must or must not be among the first `top`
results (default 20), `every` is a word each of them must mention (in its
description or in the name of the place it was taken in), and `min` the
least number of results. `"place": "Kyoto"` requires that the request is
read as pictures taken there, and `"noPlace": true` that it is not read as
a place at all (for a word such as "orange").

### What to expect

- **The first pass takes a while.** A picture takes a few seconds, so tens
  of thousands take a day or so. It runs in the background, pauses while
  the model server is off, and continues where it stopped. The Search page
  shows how far it is. New pictures are described as they arrive.
- **To fill the index before turning search on in the server**, run
  `homebackupd -config <file> index`. It describes everything that is
  missing, then exits; it is safe while the server is running.
- **What is described:** photos, and videos by one frame. The video half
  of a Live Photo is covered by its still. Thumbnails inside a Photos
  library and files in hidden folders are skipped.
- **Search in any language.** Captions are written in English; a query in
  another language is translated first.
- **Explore groups** come from the same model: after describing, it sorts
  the 300 most common tags into People, Places, Nature, Food, Animals,
  Activities, Things, and Documents. Until then Explore shows the word
  cloud only.
- **If the model server is off**, search still works on the words in the
  captions and tags.
- **Retakes are grouped.** Pictures taken at most a minute apart form a
  stack when they are nearly the same frame, or when the vision model has
  looked at both and confirmed they are retakes of one shot. Being
  described alike is not enough: two people at the same booth stay two
  tiles. Lists show one picture of a stack (the largest file) with a
  count. The model works through candidate pairs in the background, so
  stacks fill in over the first hours.
- **How search ranks.** A query is matched by meaning against each
  description, and words that literally appear in the caption or tags
  count extra. Text printed in a photo (a sign, a shirt) counts for little
  and is not part of the photo's meaning; in documents and screenshots it
  counts in full.
- Descriptions belong to a file's content, so moving, renaming, or having
  a second copy of a picture does not describe it again. The index is
  `<root>/state/search.db`; delete it to start over, for example after
  changing models.

## Share albums

Pick pictures and send someone a short link to a view-only album of
exactly those pictures. The link opens nothing else on the server.

**Make a link:** search, open a tag, or open a photo folder; click
**Select**, pick pictures, then **Share…** (or **Share these N** for all
results of a search). **Shared** in the menu lists the links, shows who
looked, and turns a link off.

Each link can be limited:

| Limit | What it does |
|---|---|
| **End date** | The link stops working after 1, 7, or 30 days. |
| **PIN** | Viewers type a PIN you send them separately. Five wrong PINs close the link for 15 minutes. |
| **E-mail addresses** | Only the people you name can open it, after proving the address is theirs. Needs Cloudflare Access (below). |
| **View only** (default) | Viewers see screen-size pictures and can play videos. Tick *Let viewers download the originals* to allow more. |

On the home network a link looks like `https://<server>:8420/s/Ab3dEf5hJk7m`
and needs nothing else. For people elsewhere the server must be reachable
from the internet; the setup below uses a Cloudflare Tunnel, so no port is
opened on your router.

### Reach the server from the internet (Cloudflare Tunnel and Access)

1. **Tunnel:** point a hostname of yours at the server with `cloudflared`
   (`service: https://localhost:8420`, `noTLSVerify: true`), and require a
   Cloudflare Access login in the tunnel itself, so nothing gets through
   without one:

   ```yaml
   ingress:
     - hostname: photos.example.com
       service: https://localhost:8420
       originRequest:
         noTLSVerify: true
         access:
           required: true
           teamName: <your team>
           audTag: [<AUD of application 1>, <AUD of application 2>]
     - service: http_status:404
   ```

2. **Two Access applications** in the Cloudflare Zero Trust dashboard:

   | Application | Address | Policy |
   |---|---|---|
   | 1. The dashboard | `photos.example.com` | Allow: your own e-mail address |
   | 2. Shared albums | `photos.example.com/s` | Allow: everyone (each visitor still signs in with a one-time code sent to their address) |

   The second, more specific application wins for share links, so friends
   reach `/s/…` and nothing else.

3. **Tell the server** in `homebackup.json`:

   ```json
   "sharing": {
     "publicURL": "https://photos.example.com",
     "access": {
       "teamDomain": "<your team>.cloudflareaccess.com",
       "audiences": ["<AUD of application 1>", "<AUD of application 2>"]
     }
   }
   ```

   Links are then made with the public address, a share can be limited to
   e-mail addresses, and **Who looked** names each viewer. The server
   checks the signed login itself, so an address cannot be faked from the
   home network.

The apps keep using the home address: they pin the server's own key,
which a tunnel does not present.

## Update, roll back, uninstall

After an update, a dashboard page that is open says so and offers to
reload; a page opened afterwards always gets the new version.

Read the [release notes](https://github.com/LeoHChen/homebackup/releases)
of the version you install first. Put the new binary in place **before**
you add settings it introduced to `homebackup.json`: the server does not
start with a setting it does not know, so an older binary cannot run with
a newer configuration. Keep a copy of the configuration that goes with
the binary you may roll back to.

**Update (macOS):**

```sh
mv ~/homebackup/bin/homebackupd ~/homebackup/bin/homebackupd.prev
cp homebackupd-<new>/homebackupd ~/homebackup/bin/homebackupd
launchctl kickstart -k gui/$(id -u)/com.homebackup.homebackupd
tail -n 5 ~/Library/Logs/homebackupd.log   # wait for "listening"
```

Always put the new binary in place as a **new file** (`mv` the old one
away first, or `mv` the new one in). Writing into the existing file with
`cp` while the server runs corrupts its code signature; macOS then kills
every launch with `load code signature error` until the file is replaced.

**The removable-volume prompt:** when the backup root is on an external
drive, macOS asks once, on the server's screen, whether `homebackupd` may
access files on that volume. Until you click **Allow** the server waits
before `listening` and the apps can't connect. An unsigned (ad-hoc) binary
is identified by its exact contents, so **every update asks again**. To be
asked only once, sign the binary with your Developer ID before installing
it; the permission then follows the signing identity across updates:

```sh
make sign CODESIGN_IDENTITY="Developer ID Application: Your Name (TEAMID)"
```

You can also grant it ahead of time under **System Settings → Privacy &
Security → Files and Folders** (or give it **Full Disk Access**).

**When the backup drive is busy** (a large download or copy onto it is
running), wait with the restart if you can. The server opens the file
catalog before it listens and loads the photo index in the background.
Health checks and file requests can proceed while Photos, Search, and
other photo views wait for the index. On a busy hard disk, reading the
databases once before restarting can speed up both steps:

```sh
cat <root>/state/catalog.db* <root>/state/search.db* > /dev/null
```

**Roll back:** `mv` `homebackupd.prev` back into place, then run
`kickstart` again. On Linux, replace `/usr/local/bin/homebackupd` and run
`sudo systemctl restart homebackupd`.

**Uninstall (macOS):** run
`launchctl bootout gui/$(id -u)/com.homebackup.homebackupd`, then delete
`~/homebackup` and the plist. Your backup stays in the root folder as plain
files.

## Troubleshooting

| Problem | Check |
|---|---|
| Server does not start | The log says `backup root ... is not available`: mount the drive or fix `root` |
| Server starts but never logs `listening` (macOS, external drive) | macOS is asking on the server's screen whether homebackupd may access the removable volume. Click Allow. See [Update](#update-roll-back-uninstall) for how to avoid the question on every update. |
| After a restart, file requests work but photo pages say the server is busy | The photo index is still loading. Check the server log for `photo index ready` or a retry message. |
| `load code signature error` in the system log, server killed at launch | The binary was overwritten in place. Replace it with a fresh file (`mv`), see [Update](#update-roll-back-uninstall). |
| Apps can't find the server | Same network? Try `curl -k https://<name>.local:8420/api/v1/health`, then enter the address by hand. Allow incoming connections in the macOS firewall. |
| Server key doesn't match | Don't pair. Someone else may be answering, or the TLS key was replaced (`<root>/state/tls/`). |
| Wrong or expired code | Run `homebackupd pair` again; codes last 10 minutes, and 5 wrong tries lock pairing for a while |
| No video or HEIC thumbnails | The startup line `thumbnails tools=[...]` lists the tools found; install `ffmpeg` |
| Finder/Files locations missing, or "HomeBackup does not have permission to open" | Pair the app first; then turn on HomeBackup under File Providers in System Settings (the Mac app's menu offers a button). `pluginkit -e use` alone does not do it. |
| After an update the server never starts, and `launchctl print gui/$(id -u)/com.homebackup.homebackupd` shows `last exit reason = OS_REASON_CODESIGNING` (macOS) | macOS remembers how the service's program was signed and refuses one signed differently (for example a development or unsigned build replacing a Developer ID build). Put the previous binary back, then install a build signed the same way as the one it replaces. |
| Deleting or moving a file in the dashboard takes minutes (macOS, external hard disk) | The service runs with low-priority disk access, so it waits while another program is busy on the same disk. It finishes on its own; let the other work complete. |
| The dashboard is slow, says the server is busy, or shows numbers "from 10 min ago"; from outside, Cloudflare answers 524 (macOS, external hard disk) | Another program is busy on the backup drive: a large download or copy onto it. The service runs with low-priority disk access and waits behind it. Signing in and the Overview keep working from what the server last read, and everything catches up when the drive is free. Nothing is lost, and no device needs pairing again. To let the server compete at normal priority instead, remove the `LowPriorityIO` and `ProcessType` keys from its LaunchAgent and load it again. |
| Dashboard shows a browser privacy warning | Expected with the server's own key. Continue, then compare the server key on the sign-in page with the one from `homebackupd pair`. |
| What is the server doing? | Dashboard → Activity shows recent log lines; the full log is `~/Library/Logs/homebackupd.log` (macOS) or `journalctl -u homebackupd` (Linux) |

## Build from source

```sh
make build            # current platform -> bin/
make all-platforms    # macOS, Linux (arm64/amd64), Windows
make test
cd apple/HomeBackupKit && swift test   # Swift client library (macOS)
```

To release, write the notes in `docs/releases/<tag>.md`, then push a tag
such as `v0.3.1`. The [release workflow](.github/workflows/release.yml)
builds every platform and publishes the archives and `SHA256SUMS` with
those notes.

Layout:

```
cmd/homebackupd/   server daemon
internal/          api, catalog (SQLite), engine, store, sources, thumbs, search (index, people), places, meta, web (dashboard), and more
apple/             HomeBackupKit (Swift library), iPhone app, File Provider, Mac app
deploy/            macOS LaunchAgent, Linux systemd unit
tools/faces/       optional face service for People (Python)
tools/pictures/    optional picture service for searching by how pictures look (Python)
api/openapi.yaml   API specification
docs/design.md     design document
docs/releases/     release notes
```

## API

The apps and the dashboard use the HTTP API in
[`api/openapi.yaml`](api/openapi.yaml). For scripts, set an admin token with
the `HOMEBACKUP_TOKEN` environment variable and send
`Authorization: Bearer <token>`. `GET /api/v1/status` reports disk space,
per-source counts and sizes, and the paired-device count;
`POST /api/v1/pair/codes` issues a pairing code; `GET /api/v1/log` returns
recent log lines.

### Device uploads

A `device-upload` source (e.g. `"iphone"`) receives files pushed by the apps
through the resumable upload API (`/api/v1/uploads`): create a session,
send chunks with `Upload-Offset`, then complete; the server verifies the
SHA-256. Interrupted uploads resume where they stopped; unfinished sessions
are removed after 7 days. When the server already holds the content
(the same SHA-256, in any source that keeps its files), creating the
session answers `"status": "exists"` with that file and nothing is sent.

`POST /api/v1/backup/known` takes `{"items": [{"name", "size", "taken"}]}`
and says, per item, whether the server has that very file (same name,
size, and capture instant), so a phone need not fetch an original to find
out. `POST /api/v1/backup/check` takes `{"sha256": [...]}` and returns
which fingerprints are `held` right now (live, in a source that keeps its
files, on disk at full size) and which are `missing`: what "safe to delete
from the phone" rests on.

### My Files (drive source)

A `drive` source (e.g. `{"id": "files", "type": "drive"}`) is a writable
drive where the home server holds the primary copy, like Google Drive or
iCloud Drive. Apps create folders (`POST /api/v1/folders`), upload files and
new versions through the upload API (with `fileId` and `baseSha256`),
rename or move (`PATCH /api/v1/files/{id}`), and delete to the trash
(`DELETE /api/v1/files/{id}`). Sources that mirror Google are read-only.

Sync clients follow `GET /api/v1/changes`: start at cursor 0, then pass
back the returned cursor. An edit made from a stale copy is never lost; it
is saved next to the file as `name (conflict from <device> <time>).ext`.
Every change keeps the previous version and the trash, as for other sources.

### Search

`GET /api/v1/search?q=<request>&limit=60&source=<id>&sort=<order>` returns
`{"mode", "total", "understood", "items": [{"file", "caption", "tags", "text", "score", "copies", "taken", "place"}]}`,
one item per distinct picture. `understood` says what the request was
taken to mean: `queries`, `when`, `media`, `camera`, `place`, `sort`, and
sometimes a question back (`ask`, `options`). `mode` is `semantic`,
`keyword` when the model server did not answer, or `browse` when the
request was only about time, place, kind, or camera. `sort` is `relevance`, `newest`, or `oldest`;
`plain=1` answers at once without asking the model what the request means. `GET /api/v1/search/status`
reports whether search is set up, how many items are described, and the
most common tags. `GET /api/v1/files/{id}/labels` returns one file's
caption and tags (404 until it is described).

Results and folder listings carry `"stack": {"id", "count"}` on a picture
that stands for several similar ones; `GET /api/v1/stacks/{id}` returns
all of them in the order they were taken.

`GET /api/v1/search?tag=<tag>&limit=&offset=` (or `kind=screenshot|document`)
lists every picture with exactly that tag, newest folder first, with
`total` for paging. `GET /api/v1/search/explore` returns the word cloud
(`words`), the tag groups with a cover file each (`groups`), and the
counts of screenshots and documents (`kinds`).

### Timeline

`GET /api/v1/timeline` returns the months that have pictures, newest
first, with a tile count each; `GET /api/v1/timeline/2024-05` returns that
month's tiles (`id`, capture time `t`, `video`, `dur`, `live`, `stack`, and
`ph`, a 4 × 4 colour placeholder). `GET /api/v1/files/{id}/info` returns
everything known about one file: date and where it comes from, zone,
camera, size, coordinates and `place` (town, region, country) with
`placeFrom` saying how the place is known (`file`, `source`, or the
guesses `nearby` and `model`), description, Live Photo video, and stack,
plus what Google Photos knew (`note`, `albums`, `people`). Capture times are wall-clock times without a
zone (`2024-05-14T10:22:33`).

`POST /api/v1/session` sets a cookie that stands for the device token on
thumbnails and file contents only, so a web page can use `<img>` and
`<video>`; `content?inline=1` serves a video for playing in place.

### Places and the map

`GET /api/v1/places` returns the `countries`, `regions`, and `towns` the
pictures were taken in, the one with the most first, each with a `key`,
`label`, `count`, a `cover` file, and the dates of its first and last
picture. `GET /api/v1/places/photos?place=<key>` lists a place's pictures
as timeline tiles, newest first (`limit`, `offset`); `cluster=<key>` and
`bbox=west,south,east,north` do the same for a cluster of the map and for
a box of coordinates.

`GET /api/v1/map?zoom=<0-22>&bbox=…` groups the pictures inside the box
for a map at that zoom (Web Mercator, 256 points at zoom 0): `clusters`
with `lat`, `lon`, `count`, `box`, `cover`, `place`, and a `key` for
`/places/photos`. `GET /api/v1/map/labels?bbox=…&limit=` returns the
largest towns in a box, and `GET /api/v1/map/world` the outlines the
dashboard draws (gzip-compressed JSON).

### People and the summary

`GET /api/v1/people` lists the `people` found (`id`, `name`, `pictures`,
a `cover` face, `first`, `last`), named ones first, with how many
pictures were `scanned` and how many are `left`; `hidden=1` includes
hidden people. `GET /api/v1/people/{id}` returns one, with the groups
that may be the same person (`maybeSame`); `…/photos` lists their
pictures as timeline tiles and `…/faces` their faces.
`PATCH /api/v1/people/{id}` takes `name`, `hidden`, and `cover`; a name
another person has merges the two. `POST …/merge {"from": [ids]}` merges
by hand, `POST …/different {"other": id}` records that two are not the
same, and `POST /api/v1/faces/move {"faces": [ids], "person": id | "new"
| "none"}` says whose a face is. `GET /api/v1/files/{id}/faces/{face}` is
the face cut out of the picture, and `GET /api/v1/files/{id}/info` lists
a picture's `faces`.

`GET /api/v1/summary` returns the numbers of the Summary page: totals,
`years`, `months`, `weekdays`, `hours`, `busiest` days, `streak`,
`cameras`, `kinds`, `tags`, places, and `people`.

### Shared albums

`POST /api/v1/shares` with `{"title", "fileIds", "expiresInHours", "pin",
"emails", "allowDownload"}` returns the share with its `url`;
`GET /api/v1/shares` lists them, `GET /api/v1/shares/{id}` adds the files
and the last 100 views, and `DELETE /api/v1/shares/{id}` turns one off.
A viewer's browser uses `/s/{id}` (the page) and `/s/{id}/api/…` (info,
unlock, thumbnails, video and permitted downloads), with no device token.

### Thumbnails

`GET /api/v1/files/{id}/thumbnail?size=small|large|xl` returns a JPEG
(256, 1024, or 2048 px). Files with `"media": "photo"` or `"video"` have one.
Small thumbnails are made in the background after each sync and cached in
`<root>/state/thumbs` by content hash. JPEG, PNG, GIF, WebP, BMP, and TIFF
work everywhere; HEIC, RAW, and video use `sips`/`qlmanage` (built into
macOS), `heif-convert`, or `ffmpeg` (`brew install ffmpeg` or
`apt install ffmpeg libheif-examples`). The startup log lists the tools found.

## License

MIT

The place names built into the server come from
[GeoNames](https://www.geonames.org/) (CC BY 4.0), and the map outlines
from [Natural Earth](https://www.naturalearthdata.com/) (public domain).
See [`internal/places/README.md`](internal/places/README.md).
