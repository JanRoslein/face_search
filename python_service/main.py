"""FaceSearch Python service.

Pipeline per image (all stages in Python, as required):
  1. Detection  - InsightFace SCRFD (det_10g.onnx) -> bboxes + det scores + 5 kps landmarks
  2. Alignment  - similarity transform on the 5 facial landmarks (eyes/nose/mouth corners)
                  onto ArcFace reference points via insightface.utils.face_align.norm_crop
  3. Embedding  - ArcFace ResNet-50 (w600k_r50.onnx, trained with the ArcFace loss) -> 512-d L2-normalized vector

Models are loaded from FS_MODELS_DIR (default: ../models/buffalo_l).
"""
import base64
import os
import threading
import time

import cv2
import numpy as np
from fastapi import FastAPI, HTTPException
from pydantic import BaseModel, Field

MODELS_DIR = os.environ.get("FS_MODELS_DIR", os.path.join(os.path.dirname(__file__), "..", "models", "buffalo_l"))
MAX_CONCURRENT_INFERENCE = int(os.environ.get("FS_MAX_INFER", "4"))

app = FastAPI(title="FaceSearch pipeline service")
_infer_lock = threading.BoundedSemaphore(MAX_CONCURRENT_INFERENCE)

_det = None
_rec = None


def _load_models():
    global _det, _rec
    from insightface.model_zoo import get_model  # imported lazily so /health works pre-load errors surface clearly
    t0 = time.time()
    _det = get_model(os.path.join(MODELS_DIR, "det_10g.onnx"))   # SCRFD detector
    _rec = get_model(os.path.join(MODELS_DIR, "w600k_r50.onnx"))  # ArcFace embedding model
    print(f"[face_search] models loaded from {MODELS_DIR} in {time.time()-t0:.1f}s", flush=True)


@app.on_event("startup")
def _startup():
    _load_models()


class PipelineRequest(BaseModel):
    image_b64: str = Field(..., description="Base64-encoded image bytes (jpg/png/webp/bmp)")
    max_faces: int = 0
    det_score_thresh: float = 0.5


class DetectRequest(PipelineRequest):
    pass


def _decode(image_b64: str) -> np.ndarray:
    try:
        raw = base64.b64decode(image_b64, validate=True)
    except Exception as e:
        raise HTTPException(status_code=400, detail=f"invalid base64: {e}")
    arr = np.frombuffer(raw, dtype=np.uint8)
    img = cv2.imdecode(arr, cv2.IMREAD_COLOR)
    if img is None:
        raise HTTPException(status_code=400, detail="could not decode image")
    return img


def _run_pipeline(img: np.ndarray, max_faces: int, det_score_thresh: float):
    from insightface.utils.face_align import norm_crop

    h, w = img.shape[:2]
    faces_out = []
    with _infer_lock:
        raw = _det.detect(img, max_num=max_faces) if max_faces > 0 else _det.detect(img)
        for f in raw:
            if f.det_score < det_score_thresh:
                continue
            bbox = [int(round(v)) for v in np.asarray(f.bbox).ravel().tolist()]
            kps = [[float(x), float(y)] for x, y in np.asarray(f.kps).reshape(-1, 2)]
            # Stage 2: align using the 5 landmarks (similarity transform to ArcFace reference frame)
            aligned = norm_crop(img, landmark=kps, image_size=240)
            # Stage 3: ArcFace embedding
            emb = _rec.get_embedding(aligned).astype(np.float32)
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


@app.get("/health")
def health():
    return {
        "status": "ok",
        "detector": "insightface SCRFD (det_10g)",
        "embedder": "ArcFace ResNet-50 (w600k_r50, 512-d)",
        "models_loaded": _det is not None and _rec is not None,
    }


@app.post("/pipeline")
def pipeline(req: PipelineRequest):
    """Full pipeline: detect -> align -> ArcFace embed."""
    img = _decode(req.image_b64)
    return _run_pipeline(img, req.max_faces, req.det_score_thresh)


@app.post("/detect")
def detect(req: DetectRequest):
    """Detection + landmarks only (no embedding)."""
    img = _decode(req.image_b64)
    h, w = img.shape[:2]
    with _infer_lock:
        raw = _det.detect(img, max_num=req.max_faces) if req.max_faces > 0 else _det.detect(img)
        faces = [
            {
                "bbox": [int(round(v)) for v in np.asarray(f.bbox).ravel().tolist()],
                "score": round(float(f.det_score), 4),
                "landmarks": [[float(x), float(y)] for x, y in np.asarray(f.kps).reshape(-1, 2)],
            }
            for f in raw if f.det_score >= req.det_score_thresh
        ]
    return {"width": int(w), "height": int(h), "faces": faces}
