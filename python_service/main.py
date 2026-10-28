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
from insightface.utils.face_align import norm_crop

MODELS_DIR = os.environ.get("FS_MODELS_DIR", os.path.join(os.path.dirname(__file__), "..", "models", "buffalo_l"))
MAX_CONCURRENT_INFERENCE = int(os.environ.get("FS_MAX_INFER", "4"))

app = FastAPI(title="FaceSearch pipeline service")


class FacePipeline:
    """Detect -> align -> ArcFace embed. One instance per process."""

    def __init__(self, models_dir: str = MODELS_DIR):
        from insightface.model_zoo import get_model  # lazy: keep `import main` side-effect-free
        t0 = time.time()
        self.det = get_model(os.path.join(models_dir, "det_10g.onnx"))    # SCRFD detector
        self.rec = get_model(os.path.join(models_dir, "w600k_r50.onnx"))  # ArcFace embedding model
        self._lock = threading.BoundedSemaphore(MAX_CONCURRENT_INFERENCE)
        print(f"[face_search] models loaded from {models_dir} in {time.time()-t0:.1f}s", flush=True)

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


@app.on_event("startup")
def _startup():
    get_pipeline()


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
    h, w = img.shape[:2]
    return {"width": int(w), "height": int(h), "faces": get_pipeline().run_detect(img, req.max_faces, req.det_score_thresh)}
