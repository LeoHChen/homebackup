# Picture service

`homebackupd` finds photos by their captions: the vision model describes
each picture once, and a search is matched against those descriptions. What
a caption leaves out cannot be found that way. This small program adds a
second way: a picture model, SigLIP 2, turns each photo's preview into a
list of numbers, and the words of a search into numbers of the same kind,
close together when the words describe the picture. `homebackupd` adds how
close they are to the caption's score.

It runs on your own computer and listens on that computer only, so no
picture leaves home. It keeps nothing.

## How much it helps

Tried on 3,000 photos of a real family library with 30 searches, the first
ten results of each judged by a vision model that looked at the photos:

| | right among the first 5 | right among the first 10 |
|---|---|---|
| captions alone | 88% | 80% |
| captions and pictures | 91% | 82% |

It helps most where a caption is silent about the look of a scene ("view
above the clouds", "people riding bicycles"); captions stay better for what
they name. With the service away, search carries on with captions alone.

## The model

[SigLIP 2](https://huggingface.co/google/siglip2-so400m-patch14-384)
(`google/siglip2-so400m-patch14-384`, about 1.1 billion parameters, 4.5 GB
download), Apache 2.0. It is downloaded from Hugging Face on first start
into `~/.cache/huggingface`, or give `--model` a folder that holds it.

## Install

Python 3.10 to 3.13. On a Mac:

```sh
mkdir -p ~/homebackup/pictures && cd ~/homebackup/pictures
# From the release archive's "pictures" folder, or tools/pictures in the repository:
cp <that folder>/pictures.py <that folder>/requirements.txt .
uv venv --python 3.12 venv && uv pip install --python venv/bin/python -r requirements.txt
```

On Linux with an NVIDIA GPU, install PyTorch for your CUDA version first, then the rest:

```sh
uv venv --python 3.12 venv
uv pip install --python venv/bin/python torch --index-url https://download.pytorch.org/whl/cu130
uv pip install --python venv/bin/python -r requirements.txt
```

## Run

```sh
venv/bin/python pictures.py
# picture service: siglip2-so400m-patch14-384 on cuda, http://127.0.0.1:8423
curl http://127.0.0.1:8423/health
```

Then tell `homebackupd` where it is, in the `search` section of
`homebackup.json`, and restart it:

```json
"search": { "...": "...", "pictures": "http://127.0.0.1:8423" }
```

`homebackupd` then sends the preview of every described photo and video,
newest first, in the background. Searches use the pictures once fifty or
more have been looked at.

To keep it running, use a LaunchAgent on macOS (as for the
[face service](../faces/README.md), with `pictures.py` and its log in place
of the face service's) or a systemd unit on Linux:

```ini
[Unit]
Description=HomeBackup picture service
After=network.target

[Service]
ExecStart=%h/homebackup/pictures/venv/bin/python %h/homebackup/pictures/pictures.py --listen 127.0.0.1:8423
Restart=on-failure
RestartSec=10

[Install]
WantedBy=default.target
```

## What to expect

On an NVIDIA GB10 a picture takes about 0.03 seconds, so ten thousand
photos take a few minutes of model time; reading the previews usually takes
longer. The model holds about 3 GB of memory on the GPU. A search asks the
service once, in well under a second.

## The interface

- `GET /health` → `{"status": "ok", "model": "siglip2-so400m-patch14-384", "device": "cuda"}`
- `POST /embed` with a JPEG or PNG as the body → `{"model", "emb"}`
- `POST /text` with `{"texts": ["a dog on a beach", ...]}` (1 to 64) →
  `{"model", "embs": [...]}`, one per text, in order.

`emb` is little-endian 32-bit floats, base64-encoded, of length one; 1,152
of them for this model. `homebackupd` compares numbers only from the model
that made them, so changing `--model` makes it look at every picture again.

Any program that answers these three requests can take its place.
