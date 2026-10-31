# FaceSearch inference service — CPU-only (onnxruntime CPU wheels, no CUDA).
# Build from the repo root:  docker build -f python_service/Dockerfile .
FROM python:3.11-slim

ENV PYTHONDONTWRITEBYTECODE=1 \
    PYTHONUNBUFFERED=1 \
    PIP_NO_CACHE_DIR=1 \
    FS_MODELS_DIR=/app/models/buffalo_l \
    FS_MAX_INFER=4

# libGL/libglib: required at import time by opencv-python (insightface's declared dep)
RUN apt-get update && apt-get install -y --no-install-recommends \
        libgl1 libglib2.0-0 \
    && rm -rf /var/lib/apt/lists/*

WORKDIR /app

COPY python_service/requirements.txt ./python_service/requirements.txt
RUN pip install -r python_service/requirements.txt

COPY python_service/ ./python_service/
# buffalo_l models (SCRFD det_10g + ArcFace w600k_r50) baked in so the image is self-contained
COPY models/buffalo_l/ ./models/buffalo_l/

# Run as a dedicated non-root user.
RUN useradd -u 10001 -M -s /usr/sbin/nologin facesearch && chown -R facesearch:facesearch /app
USER 10001:10001

EXPOSE 8001
HEALTHCHECK --interval=10s --timeout=3s --start-period=90s --retries=6 \
    CMD python -c "import urllib.request;urllib.request.urlopen('http://127.0.0.1:8001/health', timeout=2)" || exit 1

CMD ["uvicorn", "main:app", "--app-dir", "python_service", "--host", "0.0.0.0", "--port", "8001"]
