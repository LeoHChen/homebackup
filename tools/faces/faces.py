#!/usr/bin/env python3
"""A small face service for homebackupd: a picture in, the faces in it out.

homebackupd sends each photo's preview here and gets back where the faces
are and, for each, a list of numbers that is alike for pictures of the same
person. Grouping the faces into people is done by homebackupd; this program
keeps nothing and knows no names.

It runs two ONNX models: a detector (SCRFD) and a recogniser (ArcFace), as
packaged in InsightFace's "buffalo_l". See the README next to this file for
where to get them and what their licence allows.

    python faces.py --models /path/to/buffalo_l [--listen 127.0.0.1:8421]

    POST /detect   body: a JPEG or PNG    -> {"width", "height", "faces": [...]}
    GET  /health                           -> {"status": "ok", "model": "..."}
"""

import argparse
import base64
import json
import os
import sys
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

import cv2
import numpy as np
import onnxruntime as ort

# Where the eyes, the nose, and the corners of the mouth are in the 112 x 112
# picture the recogniser expects.
TEMPLATE = np.array(
    [[38.2946, 51.6963], [73.5318, 51.5014], [56.0252, 71.7366], [41.5493, 92.3655], [70.7299, 92.2041]],
    dtype=np.float32,
)

MAX_BODY = 32 << 20


def similarity(src, dst):
    """The rotation, scaling, and shift that best puts the points src on dst."""
    src_mean, dst_mean = src.mean(0), dst.mean(0)
    s, d = src - src_mean, dst - dst_mean
    u, sing, vt = np.linalg.svd(d.T @ s / len(src))
    sign = np.ones(2)
    if np.linalg.det(u) * np.linalg.det(vt) < 0:
        sign[-1] = -1
    r = u @ np.diag(sign) @ vt
    scale = (sing * sign).sum() / s.var(0).sum()
    m = np.zeros((2, 3), dtype=np.float32)
    m[:, :2] = scale * r
    m[:, 2] = dst_mean - scale * r @ src_mean
    return m


class Faces:
    def __init__(self, folder, det_size=640, threads=0):
        opts = ort.SessionOptions()
        if threads:
            opts.intra_op_num_threads = threads
        providers = ["CPUExecutionProvider"]
        self.det = ort.InferenceSession(os.path.join(folder, "det_10g.onnx"), opts, providers=providers)
        self.rec = ort.InferenceSession(os.path.join(folder, "w600k_r50.onnx"), opts, providers=providers)
        self.det_in = self.det.get_inputs()[0].name
        self.rec_in = self.rec.get_inputs()[0].name
        self.det_size = det_size
        self.model = os.path.basename(os.path.normpath(folder))
        self.lock = threading.Lock()  # one picture at a time: the models use every core already

    def detect(self, img, min_score=0.5):
        """Faces in a BGR picture: boxes (x1, y1, x2, y2), scores, five points each."""
        h, w = img.shape[:2]
        size = self.det_size
        scale = min(size / w, size / h, 1.0) if max(w, h) > size else 1.0
        nw, nh = max(1, round(w * scale)), max(1, round(h * scale))
        canvas = np.zeros((size, size, 3), dtype=np.uint8)
        canvas[:nh, :nw] = cv2.resize(img, (nw, nh), interpolation=cv2.INTER_AREA) if scale != 1.0 else img
        blob = cv2.dnn.blobFromImage(canvas, 1 / 128.0, (size, size), (127.5, 127.5, 127.5), swapRB=True)
        outs = self.det.run(None, {self.det_in: blob})
        boxes, scores, points = [], [], []
        for i, stride in enumerate((8, 16, 32)):
            sc = outs[i].reshape(-1)
            bb = outs[i + 3].reshape(-1, 4) * stride
            kp = outs[i + 6].reshape(-1, 10) * stride
            n = size // stride
            ys, xs = np.mgrid[:n, :n]
            centers = np.stack([xs, ys], -1).astype(np.float32).reshape(-1, 2) * stride
            centers = np.repeat(centers, 2, axis=0)  # two anchors at each position
            keep = sc >= min_score
            if not keep.any():
                continue
            c, b, k = centers[keep], bb[keep], kp[keep]
            boxes.append(np.stack([c[:, 0] - b[:, 0], c[:, 1] - b[:, 1], c[:, 0] + b[:, 2], c[:, 1] + b[:, 3]], -1))
            scores.append(sc[keep])
            points.append(k.reshape(-1, 5, 2) + c[:, None, :])
        if not boxes:
            return np.zeros((0, 4)), np.zeros(0), np.zeros((0, 5, 2))
        boxes, scores, points = np.concatenate(boxes) / scale, np.concatenate(scores), np.concatenate(points) / scale
        keep = cv2.dnn.NMSBoxes(
            [[float(b[0]), float(b[1]), float(b[2] - b[0]), float(b[3] - b[1])] for b in boxes],
            [float(s) for s in scores], min_score, 0.4)
        keep = np.array(keep, dtype=int).reshape(-1)
        return boxes[keep], scores[keep], points[keep]

    def embed(self, img, points):
        """The recogniser's numbers for each face, each list of length one."""
        if len(points) == 0:
            return np.zeros((0, 512), dtype=np.float32)
        crops = [cv2.warpAffine(img, similarity(p.astype(np.float32), TEMPLATE), (112, 112), borderValue=0.0) for p in points]
        out = []
        for crop in crops:  # one at a time: the model is not always exported for batches
            blob = cv2.dnn.blobFromImage(crop, 1 / 127.5, (112, 112), (127.5, 127.5, 127.5), swapRB=True)
            out.append(self.rec.run(None, {self.rec_in: blob})[0][0])
        out = np.stack(out).astype(np.float32)
        return out / np.maximum(np.linalg.norm(out, axis=1, keepdims=True), 1e-9)

    def look(self, data):
        img = cv2.imdecode(np.frombuffer(data, dtype=np.uint8), cv2.IMREAD_COLOR)
        if img is None:
            raise ValueError("not a picture this service can read")
        h, w = img.shape[:2]
        with self.lock:
            boxes, scores, points = self.detect(img)
            embs = self.embed(img, points)
        faces = []
        for b, s, p, e in zip(boxes, scores, points, embs):
            x1, y1, x2, y2 = (float(max(0.0, min(v, lim))) for v, lim in zip(b, (w, h, w, h)))
            if x2 - x1 < 2 or y2 - y1 < 2:
                continue
            eyes = float(np.linalg.norm(p[0] - p[1]))
            faces.append({
                # The box as parts of the picture's width and height.
                "x": x1 / w, "y": y1 / h, "w": (x2 - x1) / w, "h": (y2 - y1) / h,
                "score": float(s),
                # How large the face is in the picture sent, in pixels, and how
                # far apart the eyes are: a face seen from the side has them close.
                "px": int(round(max(x2 - x1, y2 - y1))),
                "eyes": eyes / max(x2 - x1, 1.0),
                "emb": base64.b64encode(e.astype("<f4").tobytes()).decode(),
            })
        return {"width": w, "height": h, "model": self.model, "faces": faces}


def handler(faces):
    class Handler(BaseHTTPRequestHandler):
        protocol_version = "HTTP/1.1"

        def reply(self, code, obj):
            body = json.dumps(obj).encode()
            self.send_response(code)
            self.send_header("Content-Type", "application/json")
            self.send_header("Content-Length", str(len(body)))
            self.end_headers()
            self.wfile.write(body)

        def do_GET(self):
            if self.path == "/health":
                self.reply(200, {"status": "ok", "model": faces.model, "dim": 512})
            else:
                self.reply(404, {"error": "not found"})

        def do_POST(self):
            if self.path != "/detect":
                self.reply(404, {"error": "not found"})
                return
            try:
                n = int(self.headers.get("Content-Length", "0"))
            except ValueError:
                n = 0
            if n <= 0 or n > MAX_BODY:
                self.close_connection = True
                self.reply(400, {"error": "send one picture of at most 32 MB"})
                return
            data = self.rfile.read(n)
            try:
                self.reply(200, faces.look(data))
            except ValueError as e:
                self.reply(422, {"error": str(e)})
            except Exception as e:  # a model error must not stop the service
                self.reply(500, {"error": str(e)})

        def log_message(self, fmt, *args):
            pass

    return Handler


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("--models", required=True, help="folder with det_10g.onnx and w600k_r50.onnx (InsightFace buffalo_l)")
    ap.add_argument("--listen", default="127.0.0.1:8421", help="address to listen on (default 127.0.0.1:8421)")
    ap.add_argument("--det-size", type=int, default=640, help="side of the square the detector looks at; a multiple of 32")
    ap.add_argument("--threads", type=int, default=0, help="processor threads to use (default: all)")
    args = ap.parse_args()
    host, _, port = args.listen.rpartition(":")
    faces = Faces(args.models, args.det_size, args.threads)
    srv = ThreadingHTTPServer((host or "127.0.0.1", int(port)), handler(faces))
    print(f"face service: {faces.model} on http://{host or '127.0.0.1'}:{port}", file=sys.stderr, flush=True)
    try:
        srv.serve_forever()
    except KeyboardInterrupt:
        pass


if __name__ == "__main__":
    main()
