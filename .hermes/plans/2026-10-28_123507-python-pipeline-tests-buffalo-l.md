# Plan: TDD verification of the Python face pipeline (insightface + buffalo_l)

Date: 2026-10-28 · Workspace: /home/parrot/Documents/face_search

## Goal

Prove with a pytest suite that the Python service's detect → align → ArcFace-embed
pipeline works correctly on the two bundled test images, fixing the insightface API
incompatibilities the tests expose — before any other backend work starts.

## Current context / assumptions

Verified facts (do not re-derive; trust these):

**Repo layout**
- `python_service/main.py` — FastAPI service: `/health`, `/pipeline`, `/detect`.
  Pipeline per image: SCRFD detect → `norm_crop` align → ArcFace embed, L2-normalized.
- `models/buffalo_l/det_10g.onnx` (17 MB) and `w600k_r50.onnx` (174 MB) — present on disk,
  load in ~1.2 s, **no network access needed** (`get_model(<path>.onnx)` never downloads).
- `test_images/faces_test.webp` — 740×426, multi-face image.
- `test_images/face_to_identify.webp` — 76×73, the low-quality input photo.
- Go backend (`upload.go:62-92`) POSTs `{"image_b64": ..., "det_score_thresh": 0.5}` to
  `/pipeline` and maps each face's `bbox[0..3]` straight into DB columns
  `faces.bbox_x, bbox_y, bbox_w, bbox_h` (`upload.go:179-181`). The frontend draws boxes the
  same way (`web/static/app.js`, `search_results.html`). **The whole app treats bbox as
  `[x, y, w, h]`.** Postgres/pgvector writes happen in Go — Python never touches the DB.

**Environment (use ONLY this interpreter; system python3 is 3.14 and lacks every ML dep)**
- `PY=/home/parrot/miniconda3/envs/face_search/bin/python` → Python 3.11.18 with
  insightface==2.1, onnxruntime==1.31.1 (CPU), opencv-python==5.0.0.93, numpy==2.4.6,
  fastapi==0.162.0, uvicorn==0.54.0 installed.
- Missing in that env: `pytest`, `httpx` → install in Task 2 (PyPI is reachable).

**CRITICAL — the existing main.py was written for an older insightface API and is broken
against the installed insightface 2.1.** Four incompatibilities, all verified against the
installed source (`.../site-packages/insightface/model_zoo/{scrfd.py,arcface_onnx.py}`,
`utils/face_align.py`) and by running inference:

1. `SCRFD.detect(img)` returns a **tuple `(det, kpss)`**: `det` is ndarray (N,5) float32
   `[x1,y1,x2,y2,score]`, `kpss` is ndarray (N,5,2). main.py iterates it as Face objects and
   reads `f.det_score / f.bbox / f.kps` → `AttributeError: 'numpy.ndarray' object has no
   attribute 'det_score'`.
2. `face_align.norm_crop(img, landmark=...)` requires `landmark` to be an **ndarray of shape
   (5,2)**; a Python list fails (`'list' object has no attribute 'shape'`).
3. `estimate_norm` asserts `image_size % 112 == 0 or image_size % 128 == 0`. main.py uses
   `image_size=240` → `AssertionError`. Use **112** (the model's native input; the rec model
   consumes exactly 112×112, so no quality is lost).
4. `ArcFaceONNX` has **no `get_embedding()` method**. It exposes `get_feat(imgs)` → ndarray
   (B,512) (it resizes to its own `input_size`, which for w600k_r50 is (112,112)).

**Ground truth measured on this machine with the fixed API (use these in assertions):**
- `faces_test.webp` @ thresh 0.5 → **exactly 5 faces**, scores descending:
  0.9161, 0.9115, 0.8894, 0.8893, 0.8645; bboxes (x1,y1,x2,y2): [548,171,585,221],
  [353,181,387,228], [261,212,298,260], [468,185,501,234], [189,203,226,254].
- `faces_test.webp` @ thresh 0.89 → exactly **2** faces (the two ≥ 0.89).
- `face_to_identify.webp` @ thresh 0.5 → **exactly 1 face**, score 0.8954, bbox [19,16,55,64].
- Embeddings: dim 512, L2 norm exactly 1.0 after normalization; CPU inference is fully
  deterministic (two runs of the same image → max |diff| = 0.0); cosine(face0, face1) on the
  multi-face image = **0.2001** (different people), self-cosine = 1.0.

**Other assumptions**
- No git repo exists yet (`git status` exits 128). Task 1 creates one.
- Scope is Python only: no Go changes, no Postgres/pgvector work, no new endpoints. The bbox
  format bug is fixed on the Python side (change output to `[x,y,w,h]`) so Go keeps working
  unchanged.

## Architecture / proposed approach

Refactor `main.py` around a small `FacePipeline` class (`detect` / `align` / `embed`
primitives + one public `process()`), loaded once via a lazy module-level singleton that the
FastAPI handlers and the tests both use — so importing `main` stays side-effect-free and the
pipeline is testable without HTTP. Tests are plain pytest in `python_service/test_pipeline.py`,
driving the class directly for stages 1–3 and FastAPI's `TestClient` for the JSON contract Go
consumes. TDD: tests first (red), then minimal fixes to main.py per bug class, committing at
each green.

## Step-by-step tasks

Set once in your shell: `PY=/home/parrot/miniconda3/envs/face_search/bin/python`
and work from the repo root: `cd /home/parrot/Documents/face_search`.

---

### Task 1 — git init + .gitignore + baseline commit (2 min)

Create `.gitignore` at the repo root with exactly this content:

```
__pycache__/
*.pyc
.pytest_cache/
data/uploads/
facesearch
```

(Keep `models/buffalo_l/*.onnx` tracked — 190 MB, but there is no download script yet and a
fresh clone must be runnable. Revisit when one exists.)

Commands:

```bash
cd /home/parrot/Documents/face_search
git init -b main
printf '__pycache__/\n*.pyc\n.pytest_cache/\ndata/uploads/\nfacesearch\n' > .gitignore
git add -A
git commit -m "baseline: existing Go backend + python pipeline service"
```

Expected: `git log --oneline` shows exactly one commit; `git status` is clean.

---

### Task 2 — install test deps into the conda env (1 min)

```bash
$PY -m pip install pytest httpx
```

Verify:

```bash
$PY -c "import pytest, httpx; print(pytest.__version__, httpx.__version__)"
```

Expected: prints two version numbers (pytest 9.x, httpx 0.2x). No other env changes.

---

### Task 3 — RED: write the detection-stage tests (5 min)

Create `python_service/test_pipeline.py` with exactly this content:

```python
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
```

Run:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected (RED): collection error — `ImportError: cannot import name 'get_pipeline' from 'main'`
(or `cannot import name 'FacePipeline'`). This is the correct red: the API under test does not
exist yet.

Commit the red tests:

```bash
git add python_service/test_pipeline.py
git commit -m "test: failing detection contract tests for FacePipeline"
```

---

### Task 4 — extract FacePipeline, port existing logic unchanged (5 min)

Goal of this step is ONLY structure: move the pipeline out of module globals into a class so
tests can target it. **Do not fix any insightface calls yet** — we want to observe the real
red errors next. In `python_service/main.py`:

1. Delete the module-level `_det = None`, `_rec = None` and the old `_load_models()` /
   `_run_pipeline()` functions.
2. Add this class (note: the loop body is the OLD logic, ported verbatim — it is still broken):

```python
class FacePipeline:
    """Detect -> align -> ArcFace embed. One instance per process."""

    def __init__(self, models_dir: str = MODELS_DIR):
        from insightface.model_zoo import get_model  # lazy: keep `import main` side-effect-free
        t0 = time.time()
        self.det = get_model(os.path.join(models_dir, "det_10g.onnx"))    # SCRFD detector
        self.rec = get_model(os.path.join(models_dir, "w600k_r50.onnx"))  # ArcFace embedding model
        self._lock = threading.BoundedSemaphore(MAX_CONCURRENT_INFERENCE)
        print(f"[face_search] models loaded from {models_dir} in {time.time()-t0:.1f}s", flush=True)

    def process(self, img: np.ndarray, max_faces: int = 0, det_score_thresh: float = 0.5):
        h, w = img.shape[:2]
        faces_out = []
        with self._lock:
            raw = self.det.detect(img, max_num=max_faces) if max_faces > 0 else self.det.detect(img)
            for f in raw:                                   # OLD API assumption — breaks on insightface 2.x
                if f.det_score < det_score_thresh:
                    continue
                bbox = [int(round(v)) for v in np.asarray(f.bbox).ravel().tolist()]
                kps = [[float(x), float(y)] for x, y in np.asarray(f.kps).reshape(-1, 2)]
                aligned = norm_crop(img, landmark=kps, image_size=240)   # OLD — also broken (see Task 7)
                emb = self.rec.get_embedding(aligned).astype(np.float32)  # OLD — also broken (see Task 7)
                n = float(np.linalg.norm(emb))
                if n > 1e-9:
                    emb = emb / n
                faces_out.append({
                    "bbox": bbox,
                    "score": round(float(f.det_score), 4),
                    "landmarks": kps,
                    "embedding": [float(v) for v in emb],
                })
        return {"width": int(w), "height": int(h), "faces": faces_out}


_pipeline = None
_pipeline_lock = threading.Lock()


def get_pipeline() -> FacePipeline:
    """Process-wide singleton; loaded once (at startup or first use)."""
    global _pipeline
    if _pipeline is None:
        with _pipeline_lock:
            if _pipeline is None:
                _pipeline = FacePipeline(MODELS_DIR)
    return _pipeline
```

3. Keep the `from insightface.utils.face_align import norm_crop` import at module top (it was
   inside `_run_pipeline` before; move it up so the class can use it).
4. Replace the startup hook body with a call to `get_pipeline()`:

```python
@app.on_event("startup")
def _startup():
    get_pipeline()
```

5. Point the handlers at the singleton:

```python
@app.get("/health")
def health():
    return {
        "status": "ok",
        "detector": "insightface SCRFD (det_10g)",
        "embedder": "ArcFace ResNet-50 (w600k_r50, 512-d)",
        "models_loaded": _pipeline is not None,
    }


@app.post("/pipeline")
def pipeline(req: PipelineRequest):
    """Full pipeline: detect -> align -> ArcFace embed."""
    img = _decode(req.image_b64)
    return get_pipeline().process(img, req.max_faces, req.det_score_thresh)


@app.post("/detect")
def detect(req: DetectRequest):
    """Detection + landmarks only (no embedding)."""
    img = _decode(req.image_b64)
    out = get_pipeline().process(img, req.max_faces, req.det_score_thresh)
    for f in out["faces"]:
        f.pop("embedding", None)
    return out
```

(`PipelineRequest` / `DetectRequest` / `_decode` stay exactly as they are now.)

Run:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected (RED, and this is the important one): all 5 tests fail with
`AttributeError: 'numpy.ndarray' object has no attribute 'det_score'`. This proves the tests
exercise real inference and pin down incompatibility #1. Do NOT commit yet.

---

### Task 5 — GREEN: fix detection for insightface 2.x (5 min)

Replace `FacePipeline.process` with lock-free primitives plus two public entry points.
**Rule: primitives never acquire the semaphore; only `process()` and `run_detect()` do**
(`BoundedSemaphore` is not re-entrant).

```python
    def detect(self, img: np.ndarray, max_faces: int = 0, det_score_thresh: float = 0.5):
        """SCRFD detection -> list of {bbox:[x,y,w,h], score, landmarks:[[x,y]x5]}."""
        if max_faces > 0:
            det_arr, kpss = self.det.detect(img, max_num=max_faces)   # insightface 2.x returns a tuple
        else:
            det_arr, kpss = self.det.detect(img)
        faces = []
        for i in range(det_arr.shape[0]):
            score = float(det_arr[i, 4])
            if score < det_score_thresh:
                continue
            x1, y1, x2, y2 = (int(round(v)) for v in det_arr[i, :4])
            kps = np.asarray(kpss[i], dtype=np.float32)               # (5, 2)
            faces.append({
                "bbox": [x1, y1, x2 - x1, y2 - y1],                   # [x,y,w,h] — what Go/DB/frontend expect
                "score": round(score, 4),
                "landmarks": [[float(x), float(y)] for x, y in kps],
            })
        return faces

    def align(self, img: np.ndarray, landmarks) -> np.ndarray:
        """Similarity-transform crop into the ArcFace reference frame (112x112)."""
        # insightface 2.x: landmark must be an ndarray of shape (5,2); image_size must be
        # divisible by 112 or 128. 112 is the rec model's native input size.
        return norm_crop(img, landmark=np.asarray(landmarks), image_size=112)

    def embed(self, aligned: np.ndarray):
        """512-d L2-normalized ArcFace embedding (insightface 2.x: get_feat, not get_embedding)."""
        emb = self.rec.get_feat(aligned)[0].astype(np.float32)
        n = float(np.linalg.norm(emb))
        if n > 1e-9:
            emb = emb / n
        return [float(v) for v in emb]

    def process(self, img: np.ndarray, max_faces: int = 0, det_score_thresh: float = 0.5):
        h, w = img.shape[:2]
        with self._lock:
            faces_out = []
            for f in self.detect(img, max_faces=max_faces, det_score_thresh=det_score_thresh):
                aligned = self.align(img, f["landmarks"])
                faces_out.append({**f, "embedding": self.embed(aligned)})
        return {"width": int(w), "height": int(h), "faces": faces_out}

    def run_detect(self, img: np.ndarray, max_faces: int = 0, det_score_thresh: float = 0.5):
        with self._lock:
            return self.detect(img, max_faces=max_faces, det_score_thresh=det_score_thresh)
```

And change the `/detect` handler to use `run_detect`:

```python
@app.post("/detect")
def detect(req: DetectRequest):
    """Detection + landmarks only (no embedding)."""
    img = _decode(req.image_b64)
    h, w = img.shape[:2]
    return {"width": int(w), "height": int(h), "faces": get_pipeline().run_detect(img, req.max_faces, req.det_score_thresh)}
```

Run:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected (GREEN): `5 passed in ~10-20s` (first run includes model load + inference warmup).

Commit:

```bash
git add python_service/main.py
git commit -m "fix: SCRFD detect() tuple API, bbox [x,y,w,h] contract for insightface 2.x"
```

---

### Task 6 — RED: add alignment + embedding tests (3 min)

Append to `python_service/test_pipeline.py`:

```python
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
```

Run:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected (RED): the 4 new tests fail — `test_alignment_output` with
`AssertionError` from `estimate_norm` (`image_size%112==0 or image_size%128==0`, because the
ported code still uses 240) and/or `'list' object has no attribute 'shape'`; the embedding
tests with `AttributeError: 'ArcFaceONNX' object has no attribute 'get_embedding'`. The original
5 stay green. Do NOT commit yet.

---

### Task 7 — GREEN: fix alignment + embedding (3 min)

The fixes are already in place from Task 5 (`align` uses `np.asarray(landmarks)` at
`image_size=112`; `embed` uses `get_feat(aligned)[0]`). If you followed the tasks in order,
nothing to change here — just re-run:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected (GREEN): `9 passed`. If any test still fails, the ported code was not fully replaced
in Task 5 — diff `main.py` against the Task 5 snippet and fix the mismatch.

Commit:

```bash
git add python_service/test_pipeline.py
git commit -m "test: alignment + embedding contract tests (norm, determinism, discriminability)"
```

---

### Task 8 — HTTP contract tests via TestClient (4 min)

Append to `python_service/test_pipeline.py`:

```python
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
```

Run:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected (GREEN, since handlers are thin wrappers): `13 passed`. If red, fix the handler in
`main.py`, not the test.

Commit:

```bash
git add python_service/test_pipeline.py
git commit -m "test: /pipeline + /health HTTP contract tests"
```

---

### Task 9 — full suite + live-server smoke test (4 min)

Full suite from a clean state:

```bash
$PY -m pytest python_service/test_pipeline.py -v
```

Expected: `13 passed in ~10-25s`.

Then prove it works outside pytest, the way Go will actually use it. In one terminal:

```bash
cd /home/parrot/Documents/face_search/python_service
$PY -m uvicorn main:app --port 8001 &
sleep 6
curl -s localhost:8001/health
# expected: {"status":"ok","detector":"insightface SCRFD (det_10g)","embedder":"ArcFace ResNet-50 (w600k_r50, 512-d)","models_loaded":true}

B64=$(base64 -w0 ../test_images/face_to_identify.webp)
curl -s localhost:8001/pipeline -H 'Content-Type: application/json' \
  -d "{\"image_b64\":\"$B64\"}" | $PY -c "import json,sys; d=json.load(sys.stdin); print(d['width'], d['height'], len(d['faces']), len(d['faces'][0]['embedding']))"
# expected: 76 73 1 512

kill %1
```

Final commit (only if anything changed):

```bash
git add -A && git commit -m "chore: verified pipeline end-to-end against live uvicorn server" || echo "nothing to commit — clean"
```

## Tests / validation summary

| # | Test file location | What it proves | Red observed in | Green after |
|---|--------------------|----------------|-----------------|-------------|
| 1 | `test_models_load` | buffalo_l loads from local paths, correct model classes, rec input 112×112 | Task 3 (ImportError) | Task 4/5 |
| 2 | `test_detect_multi_face_image` | SCRFD finds all 5 faces; bbox `[x,y,w,h]` in-bounds; 5 landmarks each | Task 3 → AttributeError | Task 5 |
| 3 | `test_detect_low_quality_photo` | 76×73 low-quality photo still yields exactly 1 face @ default threshold | same | Task 5 |
| 4 | `test_detect_threshold_filters` | `det_score_thresh=0.89` keeps exactly the 2 qualifying faces | same | Task 5 |
| 5 | `test_detect_max_faces` | `max_faces=2` caps output at top-2 by score | same | Task 5 |
| 6 | `test_alignment_output` | norm_crop yields a non-degenerate 112×112×3 uint8 crop | Task 6 (AssertionError image_size / list.shape) | Task 7 |
| 7 | `test_embedding_properties` | 512-d, L2 norm ≈ 1.0, all finite | Task 6 (AttributeError get_embedding) | Task 7 |
| 8 | `test_embedding_deterministic` | same image → identical embedding across runs (< 1e-5) | Task 6 | Task 7 |
| 9 | `test_embeddings_discriminative` | self-cosine ≈ 1.0; different-person cosine < 0.3 (measured 0.20) | Task 6 | Task 7 |
| 10-13 | HTTP tests (`/health`, `/pipeline` ×2, bad-b64 400) | exact JSON contract Go's `upload.go` unmarshals | — (green on arrival) | Task 8 |

TDD discipline: every green commit is preceded by a red run of the same command; no test is
ever weakened to pass (if one fails, fix `main.py`).

## Risks, tradeoffs, and open questions

1. **Exact-count assertions are pinned to this machine's model + onnxruntime version.**
   5 faces / 2 @0.89 / scores were measured with insightface 2.1 + onnxruntime 1.31.1 CPU. If
   deps upgrade, counts could shift by one borderline face. Mitigation: the assertions are the
   spec — if they fail after an upgrade, re-measure ground truth (run the probe in Task 5's
   `detect` directly) and update the constants deliberately, never silently.
2. **Alignment size changed from 240 → 112.** Forced by insightface 2.x (`estimate_norm`
   assert). No quality loss: w600k_r50 consumes exactly 112×112 (its `get_feat` would have
   resized any larger crop anyway), and this matches insightface's own FaceAnalysis default.
3. **bbox format change is a behavior fix, not just cosmetics.** Old code emitted `[x1,y1,x2,y2]`;
   Go stores those as x/y/w/h, so any faces already in the DB (see `data/uploads/`) have wrong
   width/height columns. Out of scope here (no migration task), but flag it before the Go side
   is exercised against real data — a one-off reprocess or SQL fix will be needed later.
4. **`/detect` endpoint computes embeddings then discards them in Task 4's intermediate state.**
   Only exists between Tasks 4 and 5 (never committed); final code uses `run_detect()` which
   skips embedding entirely.
5. **Determinism tolerance is `< 1e-5`, not exact equality** — CPU onnxruntime measured exactly
   0.0, but a future GPU provider could introduce tiny drift; the test stays valid either way.
6. **Open question (not blocking):** should `models/buffalo_l/*.onnx` stay in git (190 MB)?
   Plan says yes for now (no download script exists); revisit when one is added.
7. **Out of scope by design:** pgvector storage/retrieval, Go worker integration tests, auth,
   search endpoints. The Python service has no DB access — that stays in Go (`upload.go`).
