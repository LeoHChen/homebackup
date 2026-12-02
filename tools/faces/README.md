# Face service

`homebackupd` groups the faces in your pictures into people. Finding the
faces needs a face model, which the server does not carry: this small
program runs one beside it. `homebackupd` sends it each photo's preview
and gets back where the faces are and a list of numbers per face that is
alike for pictures of the same person. The program keeps nothing and
knows no names; grouping and naming happen in `homebackupd`.

It runs on your own computer and listens on that computer only, so no
picture and no face leaves home.

## The models

Two ONNX models from [InsightFace](https://github.com/deepinsight/insightface)'s
`buffalo_l` pack: `det_10g.onnx` (SCRFD, finds faces) and `w600k_r50.onnx`
(ArcFace, tells them apart). Together about 190 MB.

**Licence.** The InsightFace code is MIT, but these pretrained models are
published for **non-commercial research use only**. Using them on your
own family's photos at home is within that; anything commercial is not.
They are not part of this repository: you download them yourself.

## Install

Python 3.10 to 3.13 (with [uv](https://docs.astral.sh/uv/) or plain `venv`):

```sh
mkdir -p ~/homebackup/faces && cd ~/homebackup/faces
# From the release archive's "faces" folder, or tools/faces in the repository:
cp <that folder>/faces.py <that folder>/requirements.txt .

uv venv --python 3.12 venv && uv pip install --python venv/bin/python -r requirements.txt
# or: python3 -m venv venv && venv/bin/pip install -r requirements.txt

curl -LO https://github.com/deepinsight/insightface/releases/download/v0.7/buffalo_l.zip
mkdir -p models/buffalo_l && unzip -j buffalo_l.zip det_10g.onnx w600k_r50.onnx -d models/buffalo_l && rm buffalo_l.zip
```

## Run

```sh
venv/bin/python faces.py --models models/buffalo_l
# face service: buffalo_l on http://127.0.0.1:8421
curl http://127.0.0.1:8421/health
```

Then tell `homebackupd` where it is, in the `search` section of
`homebackup.json`, and restart it:

```json
"search": { "...": "...", "faces": "http://127.0.0.1:8421" }
```

To keep it running on macOS, save this as
`~/Library/LaunchAgents/com.homebackup.faces.plist` (with your own paths)
and run `launchctl bootstrap gui/$(id -u) ~/Library/LaunchAgents/com.homebackup.faces.plist`:

```xml
<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0"><dict>
  <key>Label</key><string>com.homebackup.faces</string>
  <key>ProgramArguments</key><array>
    <string>/Users/you/homebackup/faces/venv/bin/python</string>
    <string>/Users/you/homebackup/faces/faces.py</string>
    <string>--models</string><string>/Users/you/homebackup/faces/models/buffalo_l</string>
  </array>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><true/>
  <key>StandardErrorPath</key><string>/Users/you/Library/Logs/homebackup-faces.log</string>
</dict></plist>
```

Leave `ProcessType` out of the file: with `Background`, macOS keeps the
models on the slow processor cores and the first pass over a large
library takes three to four times as long.

On Linux a systemd unit with the same command does the same.

## What to expect

On an Apple M4 a picture takes about a tenth of a second, a little more
for each face in it, so ten thousand photos are done in well under an
hour. The service uses about 600 MB of memory. When it is not running,
`homebackupd` carries on without it and picks up where it stopped once it
is back.

## The interface

- `GET /health` → `{"status": "ok", "model": "buffalo_l", "dim": 512}`
- `POST /detect` with a JPEG or PNG as the body →
  `{"width", "height", "model", "faces": [{"x", "y", "w", "h", "score", "px", "eyes", "emb"}]}`.
  `x`, `y`, `w`, `h` are the box as parts of the picture's width and
  height; `px` is the face's size in pixels; `eyes` is the distance
  between the eyes over the face's width (small for a face seen from the
  side); `emb` is 512 little-endian 32-bit floats, base64-encoded, of
  length one.

Any program that answers these two requests can take its place.
