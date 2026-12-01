# Photos roadmap: a personal Google Photos on the home server

Status: M0 and M1 are built, and the first part of M7 (2026-12-01). The
remaining milestones are ordered by what unlocks the most; none has a date.

## Goal

Open the dashboard (or the iPhone app) and use your own library the way you
use Google Photos: scroll a timeline, search in plain language, browse by
people, places, and things, get memories back, and keep everything backed
up — with the photos, the index, and the models all at home.

## Principles

- **One owner.** No accounts, no social features. Sharing is a view-only
  link.
- **Nothing leaves home.** Models run on a computer of yours (today: the
  LM Studio server). No cloud API is required for any feature.
- **Files stay plain.** Photos are ordinary files in dated folders. Albums,
  people, captions, and places live in an index beside them.
- **The index is derived.** It is keyed by content hash, can be deleted and
  rebuilt, and survives moving or renaming files.
- **One Go binary**, plus optional model servers reached over HTTP. Features
  that need a model degrade gracefully when it is off.

## Where the server is today

| Piece | State |
|---|---|
| Photos and videos stored as plain files, with trash and versions | Done |
| Thumbnails for photos, RAW, and video | Done |
| Caption, tags, and legible text for every photo and video | Done |
| Search in plain language; search box in the dashboard | Done |
| Requests read by the model: dates, kind, camera, order, questions back | Done |
| Explore page: word cloud, tag groups with covers, tag browsing | Done |
| Stacks of similar shots; view-only share links | Done |
| Capture date, zone, GPS, camera, size, and duration per file in the index | Done |
| Timeline across all sources, with a full-window viewer | Done |
| Map, people, albums, memories | Missing |
| iPhone photo backup | Designed (design.md step 3), not built |

## What Google Photos does, and what to do about it

Build = planned below. Later = worth having, after the milestones. Skip =
not useful for one person at home, or needs generative models.

| Area | Google Photos | Here |
|---|---|---|
| Backup | Phone backup, original or reduced quality, "Free up space" on the device, 30-day trash | Build (M2). Originals only. Trash and versions exist. |
| Timeline | Date grid with a floating date while scrolling | Built (M1) |
| Search | People, places, things, text in photos, captions, camera models; sort by relevance or date | Things, text, dates, cameras, and sorting: done. Places: M3. People: M4. |
| Ask Photos | Conversational search and answers (Gemini, opt-in, still experimental) | Requests are read by the local model, which can ask back: built. Answers in words: M7. |
| People and pets | Face groups: name, merge, hide, choose cover; pets with people | Build (M4) |
| Places | Places collection | Build (M3), with a map |
| Collections | Favorites, Screenshots, Documents, Videos, Recently added, Archive, Locked folder | Build: screenshots and documents exist as kinds; the rest in M5 |
| Albums | Albums, auto-updating albums by face group | Build (M5); auto albums by person, place, or tag |
| Memories | Time-based and themed memories, year recap | Build (M6): on this day, trips, year in review |
| Stacks | Similar photos stacked with a top pick | Built: similar shots within a minute. Later (M6): RAW+JPEG |
| Duplicates | None documented | Build (M6): a review page for exact and near duplicates |
| Editing | Crop and filters; Magic Eraser, Best Take, AI edits and restyles | Later: crop and rotate. Skip the generative tools. |
| Sharing | Partner sharing, shared albums with comments, links | Built: view-only album links with end date, PIN, or invited addresses. Skip the rest. |
| Devices | TV screensaver, photo frames, Wardrobe | Skip |

From Apple Photos, worth copying: a first-class **Duplicates** utility,
**Receipts / Handwriting / QR codes** collections (the index already holds
legible text), and auto-built **Trips**.

## Milestones

### M0. Search and Explore (done)

Captions, tags, embeddings, search, Explore. A file of real requests with
the pictures they must find (`homebackupd search-check`) guards the ranking
when a model or a rule changes.

### M1. Timeline: the Photos tab is the front door (done)

- **Metadata in the index:** capture time as the wall clock where the
  picture was taken, its zone, GPS, camera, dimensions, duration. Read in
  Go from EXIF (JPEG, HEIC, PNG, DNG) and from QuickTime and MP4 headers,
  for every file, without the model server. A file without a date gets
  one from its name, from the shots numbered next to it, or from its
  dated folder, in that order, and the viewer says which.
- **Timeline API:** month buckets with counts, then one month's tiles.
  The page is laid out from the counts alone (square tiles), loads months
  as they scroll into view, has a year scrubber, and shows a blurred
  4 x 4 colour placeholder until a thumbnail arrives.
- **Viewer:** the full window, next and previous by key or swipe, videos
  and Live Photos playing in place, similar shots one click away, and an
  info panel (date, camera, size, place, caption, tags).
- **One library:** the timeline spans every source and shows each picture
  once.
- **Search by date and camera,** and in any order: "2024", "last summer",
  "videos from June", "newest", a camera's name.

Left for later: day headers and a justified (non-square) grid; Takeout
sidecar places and descriptions (M2); zooming in the viewer.

### M2. Keep it current: iPhone backup and Google Takeout

- **iPhone app** (design.md step 3): background backup of new photos into
  the `iphone` source, skipping content the server already has by hash.
- **Google Takeout import** for the old Google Photos library: the
  importer exists; add dates, GPS, descriptions, and albums from the JSON
  sidecars into the index.
  - [ ] TODO: export every Google Photos account with Takeout (one source
    per account), import, and merge into the dated folders without
    duplicating what is already there.
- **"Safe to delete from phone" list:** what is verified on the server.

Size: large (mostly app work). Done when a photo taken today is searchable
tomorrow without touching a computer.

### M3. Places and a map

- **Offline reverse geocoding:** GPS to city, region, country with the
  GeoNames places dataset shipped beside the binary. No lookup service.
- **Places** in Explore, a place line in the info panel, and place words
  in search ("Lisbon", "Yosemite").
- **Map view** with clustered photos. Decision needed: online map tiles
  (simple) or a downloaded tile file served by the server (fully offline).

Size: medium. Depends on M1.

### M4. People and pets

Needs a face model, which the LM Studio server cannot run. Two workable
choices, both ONNX and both fine for personal use:

| Choice | Notes |
|---|---|
| InsightFace `buffalo_l` (what Immich uses) | Best accuracy. Pretrained weights are licensed for non-commercial use only. About 330 MB. |
| YuNet + SFace (what PhotoPrism uses by default) | MIT detector, lighter, weaker on children and across many years. |

- **A small face service** (Python + ONNX Runtime) on the server or on the
  machine that runs the models: image in, face boxes and embeddings out.
  The server calls it like it calls the model server today.
- **Clustering in the server:** incremental, nearest-neighbour based, with
  a nightly second pass for faces that had too few neighbours at first.
  Start from Immich's defaults (distance 0.5, at least 3 faces).
- **People page:** name, merge, split, hide, choose a cover. Names become
  searchable ("Mom at the beach") and filterable, and feed auto albums.
- **Pets:** later; the captions already find "dog" and "cat".

Size: large. Done when naming about twenty people covers most of the
library and wrong merges can be fixed in two clicks.

### M5. Albums, favorites, archive

- **Albums:** manual, plus auto albums by person, place, tag, or date
  range. Takeout albums are imported.
- **Favorites, archive** (hidden from the timeline, still searchable), and
  a **hidden** collection behind a second confirmation.
- **Fix-ups:** edit caption, date, and place; re-describe one photo.
- **Share links** (built): a view-only album behind a short link, limited
  by end date, PIN, or invited e-mail addresses.

Size: medium.

### M6. Memories and utilities

- **Memories:** on this day, trips (clusters in time and place away from
  home), a year in review. Titles written by the local model.
- **Stacks:** Live Photos, bursts, RAW+JPEG, and near-identical shots
  shown as one tile with a top pick.
- **Utilities:** duplicates review (exact and near), receipts, documents,
  screenshots, QR codes, large videos, storage by year.

Size: medium. Depends on M1; trips depend on M3.

### M7. Ask your photos

- **Conversational search (first part built):** the local model turns
  "what did we eat on the trip last May?" into a plan: what the pictures
  show, in up to three phrasings, plus dates, kind, camera, and order. It
  asks a question back when the request depends on something the library
  cannot know. Still to do: place and people filters (after M3 and M4),
  follow-up questions that remember the conversation, and answers in
  words that cite the photos used.
- **Better matching:** add an image embedding model (SigLIP 2 family) for
  "find similar" and for things captions miss; replace the text embedding
  model with a multilingual one so Chinese queries need no translation.

Size: medium. Depends on M1, M3, M4 for the filters to mean anything.

## Across all milestones

- **Deploying:** on macOS a server build must be signed the same way as
  the one it replaces. A release checklist (or CI that signs) removes that
  manual step.
- **Disk priority:** the service runs with low-priority disk access, so
  bulk work must not compete with it on the external drive. Indexers
  should read through the server or run when it is idle.
- **Search quality:** keep a small set of real queries with expected
  photos, and run it when a model or the ranking changes
  (`homebackupd search-check`, built).
- **Index schema:** `search.db` has a table for file metadata and grows
  tables for places, faces, people, and albums. Albums, names, and favorites are not derivable, so
  that part must be backed up with the catalog.

## Sources

Google Photos help: backup quality
(support.google.com/photos/answer/6220791), trash (…/6128858), locked
folder (…/10694388), partner sharing (…/7378858), stacks (…/14169846),
collections (…/9454489), Ask Photos (…/15235862, …/15318661), search
(…/6128838), face groups (…/6128850), albums (…/6131416). Collections
redesign: 9to5google.com/2026/10/26/google-photos-collections-redesign.

Self-hosted projects: Immich facial recognition, search, reverse
geocoding, duplicates, and remote machine learning (docs.immich.app);
PhotoPrism face recognition and stacks (docs.photoprism.app); Ente machine
learning (ente.com/ml); InsightFace model zoo and licence
(github.com/deepinsight/insightface).
