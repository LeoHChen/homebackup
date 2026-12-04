# Photos roadmap: a personal Google Photos on the home server

Status: M0, M1, M3, and M4 are built. M2 still needs a real iPhone run
and Google Takeout import. M5 includes manual, automatic, and imported albums,
Favorites, and Archive. The first part of M7 is built. The remaining milestones are ordered by
what unlocks the most; none has a date.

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
| Town, region, and country of every picture with coordinates, without a lookup service | Done |
| Places in Explore, a map with clusters, search by place | Done |
| Google Takeout import with descriptions, places, albums, and people | Done on test exports. The Albums page groups imported pictures by album name. |
| iPhone photo backup that skips what the server holds; "Free up space" | Built, compiled, and unit-tested; not yet tried on a phone |
| People: faces grouped and named, searchable; a summary of the library | Built; to be tried |
| Albums, memories | Manual, automatic, and imported albums built. Memories are pending. |

## What Google Photos does, and what to do about it

Build = planned below. Later = worth having, after the milestones. Skip =
not useful for one person at home, or needs generative models.

| Area | Google Photos | Here |
|---|---|---|
| Backup | Phone backup, original or reduced quality, "Free up space" on the device, 30-day trash | Built (M2), to be tried on a phone. Originals only. Trash and versions exist. |
| Timeline | Date grid with a floating date while scrolling | Built (M1) |
| Search | People, places, things, text in photos, captions, camera models; sort by relevance or date | Things, text, dates, cameras, places, people by name, and sorting: done. |
| Ask Photos | Conversational search and answers (Gemini, opt-in, still experimental) | Requests are read by the local model, which can ask back: built. Answers in words: M7. |
| People and pets | Face groups: name, merge, hide, choose cover; pets with people | People: built (M4). Pets: later. |
| Places | Places collection | Built (M3), with a map |
| Collections | Favorites, Screenshots, Documents, Videos, Recently added, Archive, Locked folder | Build: screenshots and documents exist as kinds; the rest in M5 |
| Albums | Albums, auto-updating albums by face group | Built in M5, including rules for person, place, tag, and date |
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

### M2. Keep it current: iPhone backup and Google Takeout (built; to be tried)

- **iPhone app:** a backup run first asks the server which originals it
  has by name, size, and capture time (nothing is downloaded for those),
  then fingerprints and uploads the rest. The server stores nothing whose
  content it already holds, in whatever source. A run starts when the app
  opens, shortly after a new photo while the app is awake, and from a
  background task when iOS grants one.
- **Google Takeout import:** dates, places (also those set by hand),
  descriptions, albums, people, and favorites from the JSON sidecars are
  kept in the catalog by content hash (they cannot be made again once the
  export is deleted), shown in the viewer, used for the map, and searched.
  Content the server already holds is not stored again; what Google knew
  is attached to the copy that is there. Trashed items are left out.
- **Free up space:** the phone lists what is safe to delete: photos whose
  originals it fingerprinted itself and whose fingerprints the server
  holds at that moment, on disk, in a source that keeps its files.

Still to do:

- [ ] Try the iPhone app on a phone: a first run against a large library,
  a background run, and "Free up space" with a few photos.
- [ ] Export every Google Photos account with Takeout (one source and one
  inbox per account) and import.
- Uploads stop when iOS suspends the app. A background upload session
  would let a long first run finish unattended.
- Edits, albums, and favorites made on the phone are not backed up.
- `.tgz` Takeout exports must be extracted first.

Done when a photo taken today is searchable tomorrow without touching a
computer.

### M3. Places and a map (done)

- **Offline reverse geocoding:** coordinates to town, region, and country
  with the GeoNames list of towns of 500 people and more, built into the
  binary (3.4 MB). A large town pulls harder than a nearer small one, so
  a picture is in the city rather than in the suburb next to it. Far from
  any town the country comes from the map outlines.
- **Places** in Explore, a place line in the info panel, a page per place,
  and place words in search ("Lisbon", "beach in Hawaii"): a name the
  library has pictures from limits the search to pictures taken there,
  any other is searched as a word. The model is told the library's main
  places and returns a place of its own.
- **Map view** with clusters that show the newest picture and a count.
  The decision on tiles: the map is drawn from Natural Earth outlines and
  GeoNames town names built into the server (0.25 MB), so nothing leaves
  home by default; a tile server can be named in the configuration for
  streets, at the cost of that server seeing which areas are looked at.

- **Pictures without coordinates** get a place by a guess: from pictures
  taken minutes apart, else from the vision model, which is shown the
  picture and where the day's other pictures were taken. The model's
  answer counts only where the library has other pictures; otherwise it
  is kept as an idea for the viewer. `homebackupd place-check` measures
  the model against pictures whose place is known.

Left for later: correcting a place by hand (M5); names of parks,
landmarks, and neighbourhoods; trips (M6).

### M4. People and pets (built; to be tried)

- **A face service** (`tools/faces`: Python, ONNX Runtime, InsightFace
  `buffalo_l`) beside the server: a picture in, face boxes and embeddings
  out. The server calls it like it calls the model server and carries on
  without it. The models are licensed for non-commercial use and are
  downloaded by the owner, not shipped. YuNet + SFace (MIT) would be the
  lighter, weaker alternative behind the same two requests.
- **Grouping in the server:** a face joins the person of the face it is
  most like (cosine 0.5; 0.6 for small or turned faces); three good faces
  that are alike start a person. Groups whose average faces are very much
  alike (0.7) are merged at once; where they are rather alike (0.42) the
  owner is asked. One person is not twice in a picture: groups that
  share a picture stay apart, which is what keeps siblings from merging.
- **People page:** "Who is this?" one person at a time, name, merge,
  review faces, hide. Names are searchable ("Anna at the beach"), and
  the viewer shows who is in a picture.
- **Summary page:** the library in numbers, with the people and places
  with the most pictures.

Left for later: choosing a cover in the dashboard (the API has it); pets
(the captions already find "dog" and "cat"); auto albums by person (built in M5);
keeping names when the index is rebuilt from nothing.

### M5. Albums, favorites, archive

- **Manual and Takeout albums (built):** create, rename, add and remove
  pictures, delete an album, and browse albums imported from Google Takeout.
- **Automatic albums (built)** update as pictures match a person name, place,
  tag, or inclusive date range. Rules are editable and stored in the catalog.
- **Favorites and Archive (built)** support individual and bulk edits. Favorites
  include imported Takeout stars. Archived pictures leave the timeline and
  remain in albums and search.
- A **hidden** collection behind a second confirmation.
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
  cannot know, and limits the search to a place or to people named in
  it. Still to do: follow-up questions that remember the conversation,
  and answers in words that cite the photos used.
- **Better matching:** add an image embedding model (SigLIP 2 family) for
  "find similar" and for things captions miss; replace the text embedding
  model with a multilingual one so Chinese queries need no translation.

Size: medium. Depends on M1, M3, M4 for the filters to mean anything.

### M8. Learn search preferences on the local Spark

The dashboard collects explicit query–photo judgments. **Good match** promotes a photo
on the next relevance search for the same words. **Poor match** hides it from those
results immediately, including subsequent pages and searches. Open **Hidden for
this search** to undo a vote or flag an excluded subject, a missing subject or an
inaccurate caption. The catalog stores one editable example per query
and content hash, including the caption, tags, rank and model names at the time of
the vote. **Search → Export feedback** downloads these examples as private JSONL.

1. **Build a private benchmark.** Judge both good results and convincing near misses.
   Include detail shots, portraits, exclusions, places and ordinary searches. Review a
   sample further down each list. Keep unjudged items unlabeled. Reserve whole query
   families for evaluation and keep duplicate photos and bursts in the same partition.
   Measure the baseline with personal vote overrides off to avoid giving it the answers.
2. **Train a small text reranker on Spark.** Use the existing retriever to generate
   candidates. Score each query together with a candidate caption and tags. Compare
   an off-the-shelf reranker against one trained on the owner's positive and negative
   pairs. Keep examples with inaccurate captions for a separate visual review set.
   A caption-only model cannot recover details absent from its inputs. Run experiments
   outside interactive search hours. [Sentence Transformers training guide](https://www.sbert.net/docs/cross_encoder/training_overview.html)
3. **Test on unseen searches.** Compare top-ten ranking quality (nDCG@10), the number of
   explicit exclusion violations, relevant pictures retrieved before reranking, and
   end-to-end latency. Run the existing private search checks too. Promote a versioned
   reranker only when it beats the baseline on the held-out judgments and meets the
   owner's latency budget. Keep the existing ranker as a fallback.
4. **Decide whether to tune vision.** If caption errors dominate, collect corrected
   captions for an opt-in set of images and compare a vision adapter against the
   current captioner on unseen images. Evaluate an embedding change separately,
   since it requires recomputing library vectors. [NVIDIA DGX Spark playbooks](https://build.nvidia.com/spark)

Feed additional judgments into subsequent offline evaluations. The dataset export and
per-query ranking are implemented. Model training, benchmarking and serving a learned
reranker are future work.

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
- **Index schema:** `search.db` has tables for file metadata, faces, and
  people (the names too, for now). Places are worked out from coordinates
  each time. Albums, names, and favorites are not derivable, so they live
  in the catalog (`origins` today) and are backed up with it.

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
