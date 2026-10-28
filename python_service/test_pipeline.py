"""Contract tests for the FaceSearch Python pipeline (insightface 2.x, buffalo_l).

Run from the repo root:
    /home/parrot/miniconda3/envs/face_search/bin/python -m pytest python_service/test_pipeline.py -v
"""
from pathlib import Path

import cv2
import numpy as np
import pytest

REPO_ROOT = Path(__file__).resolve().parent.parent
MULTI_FACE_IMG = REPO_ROOT / "test_images" / "faces_test.webp"        # 740x426, 5 faces
LOW_QUALITY_IMG = REPO_ROOT / "test_images" / "face_to_identify.webp"  # 76x73, 1 face


@pytest.fixture(scope="session")
def pipeline():
    from main import get_pipeline
    return get_pipeline()


# ---------- stage 0: model loading ----------

def test_models_load(pipeline):
    assert type(pipeline.det).__name__ == "SCRFD"
    assert type(pipeline.rec).__name__ == "ArcFaceONNX"
    assert tuple(pipeline.rec.input_size) == (112, 112)


# ---------- stage 1: detection ----------

def test_detect_multi_face_image(pipeline):
    img = cv2.imread(str(MULTI_FACE_IMG))
    faces = pipeline.detect(img)
    assert len(faces) == 5                      # ground truth for this fixed image + model
    h, w = img.shape[:2]
    for f in faces:
        x, y, bw, bh = f["bbox"]                # contract: [x, y, w, h] (Go/DB/frontend expect this)
        assert 0 <= x and 0 <= y and x + bw <= w and y + bh <= h   # bbox inside image
        assert bw > 0 and bh > 0
        assert f["score"] >= 0.5                # default threshold
        assert len(f["landmarks"]) == 5         # 5 kps: eyes, nose, mouth corners


def test_detect_low_quality_photo(pipeline):
    img = cv2.imread(str(LOW_QUALITY_IMG))      # 76x73 — tiny, low quality
    faces = pipeline.detect(img)
    assert len(faces) == 1                      # face still found at the default threshold
    x, y, bw, bh = faces[0]["bbox"]
    h, w = img.shape[:2]
    assert 0 <= x and 0 <= y and x + bw <= w and y + bh <= h


def test_detect_threshold_filters(pipeline):
    img = cv2.imread(str(MULTI_FACE_IMG))
    strict = pipeline.detect(img, det_score_thresh=0.89)
    assert len(strict) == 2                     # only the two faces >= 0.89 remain (ground truth)
    assert all(f["score"] >= 0.89 for f in strict)


def test_detect_max_faces(pipeline):
    img = cv2.imread(str(MULTI_FACE_IMG))
    top2 = pipeline.detect(img, max_faces=2)
    assert len(top2) == 2


# ---------- stage 2: alignment ----------

def test_alignment_output(pipeline):
    img = cv2.imread(str(MULTI_FACE_IMG))
    face = pipeline.detect(img)[0]
    aligned = pipeline.align(img, face["landmarks"])
    assert aligned.shape == (112, 112, 3)
    assert aligned.dtype == np.uint8
    assert float(aligned.mean()) > 5.0          # not a black crop — face content present


# ---------- stage 3: embedding ----------

def test_embedding_properties(pipeline):
    img = cv2.imread(str(LOW_QUALITY_IMG))
    face = pipeline.detect(img)[0]
    emb = np.asarray(pipeline.embed(pipeline.align(img, face["landmarks"])))
    assert emb.shape == (512,)
    assert float(np.linalg.norm(emb)) == pytest.approx(1.0, abs=1e-4)   # L2-normalized
    assert bool(np.isfinite(emb).all())


def test_embedding_deterministic(pipeline):
    img = cv2.imread(str(MULTI_FACE_IMG))
    e1 = np.asarray(pipeline.process(img)["faces"][0]["embedding"])
    e2 = np.asarray(pipeline.process(img)["faces"][0]["embedding"])
    assert float(np.max(np.abs(e1 - e2))) < 1e-5   # CPU onnxruntime is deterministic (measured: 0.0)


def test_embeddings_discriminative(pipeline):
    faces = pipeline.process(cv2.imread(str(MULTI_FACE_IMG)))["faces"]
    e0, e1 = np.asarray(faces[0]["embedding"]), np.asarray(faces[1]["embedding"])
    assert float(e0 @ e0) == pytest.approx(1.0, abs=1e-4)   # self-similarity ~ 1
    assert float(e0 @ e1) < 0.3                              # different people (measured: 0.2001)


# ---------- HTTP contract (what the Go backend consumes) ----------

import base64


@pytest.fixture(scope="session")
def client():
    from fastapi.testclient import TestClient
    from main import app, get_pipeline
    get_pipeline()                       # load once; startup event below is then a no-op
    with TestClient(app) as c:           # context manager fires the startup/shutdown events
        yield c


def _b64(path):
    return base64.b64encode(Path(path).read_bytes()).decode()


def test_health(client):
    r = client.get("/health")
    assert r.status_code == 200
    body = r.json()
    assert body["status"] == "ok"
    assert body["models_loaded"] is True


def test_pipeline_endpoint_multi_face(client):
    r = client.post("/pipeline", json={"image_b64": _b64(MULTI_FACE_IMG), "det_score_thresh": 0.5})
    assert r.status_code == 200
    body = r.json()
    assert (body["width"], body["height"]) == (740, 426)
    assert len(body["faces"]) == 5
    for f in body["faces"]:
        assert len(f["bbox"]) == 4 and len(f["landmarks"]) == 5
        assert len(f["embedding"]) == 512


def test_pipeline_endpoint_low_quality(client):
    r = client.post("/pipeline", json={"image_b64": _b64(LOW_QUALITY_IMG)})
    assert r.status_code == 200
    body = r.json()
    assert (body["width"], body["height"]) == (76, 73)
    assert len(body["faces"]) == 1
    assert len(body["faces"][0]["embedding"]) == 512


def test_pipeline_rejects_bad_base64(client):
    r = client.post("/pipeline", json={"image_b64": "not-valid-base64!!!"})
    assert r.status_code == 400
