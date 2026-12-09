#!/usr/bin/env python3
"""A small picture model service for homebackupd: finding pictures by how
they look, not only by what their captions say.

homebackupd sends each photo's preview here and gets back a list of numbers
for it. It sends the words of a search too, and gets numbers of the same
kind: close to a picture's when the words describe the picture. This
program keeps nothing.

It runs SigLIP 2 (google/siglip2-so400m-patch14-384 by default), with
PyTorch, on an NVIDIA GPU, an Apple GPU, or the CPU. See the README next to
this file.

    python pictures.py [--listen 127.0.0.1:8423] [--model <name or folder>]

    POST /embed   body: a JPEG or PNG             -> {"model", "emb"}
    POST /text    {"texts": ["a dog on a beach"]}  -> {"model", "embs": [...]}
    GET  /health                                   -> {"status": "ok", "model": "..."}

"emb" is base64 of little-endian float32 numbers, unit length.
"""

import argparse
import base64
import io
import json
import os
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import numpy as np
import torch
from PIL import Image, ImageOps
from transformers import AutoModel, AutoProcessor

MAX_BODY = 32 << 20
MAX_TEXTS = 64


def pick_device():
    if torch.cuda.is_available():
        return 'cuda', torch.float16
    if getattr(torch.backends, 'mps', None) and torch.backends.mps.is_available():
        return 'mps', torch.float16
    return 'cpu', torch.float32


class Pictures:
    def __init__(self, model, device=None):
        self.device, self.dtype = pick_device() if device is None else (device, torch.float32 if device == 'cpu' else torch.float16)
        self.model = AutoModel.from_pretrained(model, dtype=self.dtype).to(self.device).eval()
        self.processor = AutoProcessor.from_pretrained(model)
        self.name = os.path.basename(model.rstrip('/'))
        # One picture or request at a time on the GPU.
        self.lock = threading.Lock()

    @staticmethod
    def _unit(t):
        v = t.float().cpu().numpy().astype('<f4')
        return v / np.linalg.norm(v, axis=-1, keepdims=True)

    @staticmethod
    def _features(out):
        # Newer versions of transformers return an output object.
        return getattr(out, 'pooler_output', out)

    def picture(self, data):
        img = ImageOps.exif_transpose(Image.open(io.BytesIO(data))).convert('RGB')
        px = self.processor(images=[img], return_tensors='pt')['pixel_values'].to(self.device, self.dtype)
        with self.lock, torch.inference_mode():
            return self._unit(self._features(self.model.get_image_features(pixel_values=px)))[0]

    def texts(self, texts):
        # SigLIP was trained on lower-case captions padded to 64 tokens; a
        # caption reads like "a photo of ...".
        texts = [f'a photo of {t.strip().lower()}' for t in texts]
        enc = self.processor(text=texts, padding='max_length', max_length=64, truncation=True,
                             return_tensors='pt').to(self.device)
        with self.lock, torch.inference_mode():
            return self._unit(self._features(self.model.get_text_features(**enc)))


def b64(v):
    return base64.b64encode(np.ascontiguousarray(v, dtype='<f4').tobytes()).decode()


def make_handler(pics):
    class Handler(BaseHTTPRequestHandler):
        def _send(self, code, obj):
            body = json.dumps(obj).encode()
            self.send_response(code)
            self.send_header('Content-Type', 'application/json')
            self.send_header('Content-Length', str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def _body(self):
            n = int(self.headers.get('Content-Length') or 0)
            if n <= 0 or n > MAX_BODY:
                raise ValueError('missing or too large body')
            return self.rfile.read(n)

        def do_GET(self):
            if self.path == '/health':
                return self._send(200, {'status': 'ok', 'model': pics.name, 'device': pics.device})
            self._send(404, {'error': 'not found'})

        def do_POST(self):
            try:
                if self.path == '/embed':
                    return self._send(200, {'model': pics.name, 'emb': b64(pics.picture(self._body()))})
                if self.path == '/text':
                    texts = json.loads(self._body()).get('texts')
                    if not isinstance(texts, list) or not texts or len(texts) > MAX_TEXTS or not all(isinstance(t, str) for t in texts):
                        raise ValueError(f'"texts" must be a list of 1 to {MAX_TEXTS} strings')
                    return self._send(200, {'model': pics.name, 'embs': [b64(v) for v in pics.texts(texts)]})
                self._send(404, {'error': 'not found'})
            except (ValueError, OSError, Image.UnidentifiedImageError) as exc:
                self._send(400, {'error': str(exc)})
            except Exception as exc:  # the model failed: report it, keep serving
                self._send(500, {'error': str(exc)})

        def log_message(self, *args):
            pass

    return Handler


def main():
    ap = argparse.ArgumentParser(description=__doc__.split('\n')[0])
    ap.add_argument('--listen', default='127.0.0.1:8423', help='host:port (default 127.0.0.1:8423)')
    ap.add_argument('--model', default='google/siglip2-so400m-patch14-384',
                    help='Hugging Face model name or a folder holding it')
    ap.add_argument('--device', choices=['cuda', 'mps', 'cpu'], help='default: the fastest found')
    a = ap.parse_args()
    host, port = a.listen.rsplit(':', 1)
    pics = Pictures(a.model, a.device)
    srv = ThreadingHTTPServer((host, int(port)), make_handler(pics))
    print(f'picture service: {pics.name} on {pics.device}, http://{a.listen}', flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        sys.exit(0)


if __name__ == '__main__':
    main()
