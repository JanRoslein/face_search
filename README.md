# FaceSearch

FaceSearch is a self-hosted, offline face-search application for law-enforcement workstations. It helps officers find visually similar faces across large local image collections (for example, images extracted from a forensic bit-copy of a seized device).

The system runs locally in Docker. It does **not** connect to online face databases, social networks, or cloud AI services. All images, face detections, embeddings, and audit data stay in your local environment.

> **Important:** FaceSearch is a decision-support tool. Matches are similarity candidates and must always be reviewed and confirmed by a qualified officer. It must not be used as the sole basis for an adverse legal decision.

---

## Who it is for

- Police investigators and digital-forensics officers working with large local image sets.
- Units that need to quickly narrow millions of files to a manageable set of candidate images containing a specific person.

## Typical use cases

### 1) CSAM / victim identification (typical forensic workflow)
An officer has a recent reference photo of a victim (or another lawful reference image) and a large local dataset from a seized device/bit-copy. FaceSearch can:

1. Index faces found in the seized image set.
2. Compare the reference face against the indexed faces.
3. Return the most similar candidates for manual review.

This can reduce manual review time when investigators need to locate images of the same person among a very large collection.

### 2) Searching for a person in seized device images
Given a known person’s face (from a case photo), search local case images for possible matches.

### 3) Linking appearances inside one case
Select a detected face from one image and find similar faces in the same case or in other cases you have access to.

### 4) Triage of large forensic image dumps
Use face detection/indexing results to focus review on images where faces were actually detected.

---

## How it works

1. **Create a case** (dashboard).
2. **Upload images** (drag & drop, file picker, folder picker, or ZIP). Uploads are stored in the case’s local data directory.
3. **Background indexing** starts automatically:
   - image is decoded
   - faces are detected (SCRFD/InsightFace)
   - each face is aligned/cropped
   - a face embedding (ArcFace-style vector) is computed
   - embedding is stored in PostgreSQL/pgvector
4. **Search** by selecting an existing detected face or uploading a probe image.
5. **Review results** (similarity score), tag relevant hits, and export tagged images.

Processing is queued and runs in the background. You can close the page and return later; progress is visible in the case view. Indexing can be stopped/resumed.

### Components

| Component | Role |
|---|---|
| `api` (Go + Gin) | Web UI, auth, case management, upload queue, search API |
| `python` (FastAPI + InsightFace/ONNX Runtime) | Face detection/alignment/embedding (`/pipeline`) |
| `db` (PostgreSQL + pgvector) | Users, cases, images, faces, embeddings, audit log |

---

## Recommended pipeline for very large datasets (millions of images)

Face detection/embedding is fast per image, but **reading, decoding, and transferring millions of files is not free**. For best throughput and lower resource use, pre-filter the dataset before FaceSearch indexing:

1. **Deduplicate** files first (exact hash / perceptual hash) to avoid repeated work.
2. **Filter obvious non-candidates** before face indexing:
   - remove icons/thumbnails/tiny images (for example files below ~10,000 pixels, or very small dimensions such as < 80×80; choose threshold per case)
   - skip unsupported/corrupt files
   - optionally skip screenshots/UI assets by path/type rules where appropriate
3. **People/object prefilter (optional but useful at very large scale):** run a fast CNN/classifier or lightweight detector to keep only images likely containing people/faces. This can significantly reduce I/O and indexing volume.
4. **Then upload the positive subset to FaceSearch** for face detection + embedding + similarity search.
5. **Run FaceSearch on the reduced set** and review candidates manually.

### What is the optimal pipeline?

There is no single best pipeline for every case; it depends on data quality and hardware. A practical default:

- **Small/medium set (thousands to low hundreds of thousands):** go directly to FaceSearch indexing (it already skips non-images and processes in a worker queue).
- **Large set (hundreds of thousands to millions):** hash dedup + size/icon filter + fast person-detection prefilter + FaceSearch face indexing.
- **Very noisy dumps (app caches, icons, UI bundles):** aggressive prefiltering first (file type, size, path rules, person detector) usually saves the most total time.

Practical rule: use the cheapest filter first (metadata/size/hash), then medium-cost (simple CNN/person classifier), then the most specific step (face detection/embedding and similarity search).

---

## Installation (Docker, CPU)

### Prerequisites
- Docker + Docker Compose
- Git LFS (required to download model weights)
- Local machine with enough disk space for images + DB

### 1) Clone (with LFS)

```bash
git lfs install
git clone git@github.com:JanRoslein/face_search.git
cd face_search
git lfs pull
```

If model files in `models/buffalo_l/` look like small text pointer files, run `git lfs pull`.

### 2) Configure environment

```bash
cp .env.example .env
```

Set at least:
- `FS_DB_PASSWORD`
- `FS_ADMIN_USERNAME` (6 digits)
- `FS_ADMIN_PASSWORD`

### 3) Start

```bash
docker compose up --build -d
```

Open: http://localhost:8080

### 4) Sign in
Use the admin credentials from `.env`.

---

## Models

The Python service loads ONNX models from `models/buffalo_l/`:
- `det_10g.onnx` (face detector)
- `w600k_r50.onnx` (face embedding model)

These are stored via Git LFS in this repository.

**Model-weight license (separate from code):** the bundled `buffalo_l` weights are third-party InsightFace models and are available for **non-commercial research purposes only** (not under this repo's Apache-2.0 code license). See [`models/buffalo_l/MODEL-LICENSE.txt`](models/buffalo_l/MODEL-LICENSE.txt) and [`NOTICE`](NOTICE). For commercial use, obtain a commercial InsightFace model license or replace these with your own trained / properly licensed models.

---

## Security and operational notes

- Designed for **local/offline** use; do not expose publicly without hardening.
- Change default/admin credentials and use strong passwords.
- Keep the host, Docker images, and OS patched.
- The app stores biometric-derived data (face embeddings) and case images locally; protect storage with disk encryption and access control according to your organization’s rules.
- Review audit logs and user access regularly.
- Use role-based access and case sharing only when necessary.

---

## EU AI Act / legal compliance note (informational, not legal advice)

This section is a technical orientation for officers and administrators. It is **not legal advice**. Always consult your organization’s legal/data-protection officer.

### Relevant AI Act points (EU)

- **Real-time remote biometric identification in publicly accessible spaces for law enforcement** is prohibited in principle under Article 5(1)(h), with narrow, strictly regulated exceptions (e.g., targeted victim search, imminent threat, certain serious offences) and national authorization/safeguards.
- **Post/remote biometric identification systems** (not the real-time public-space prohibition case) are generally treated as **high-risk AI** under Annex III (biometrics, point 1(a)), where permitted by law.
- **Biometric categorisation** inferring sensitive attributes is prohibited (Article 5(1)(g), with narrow exceptions).
- High-risk AI systems require obligations such as risk management, data governance, documentation/logging, transparency, human oversight, accuracy/robustness/cybersecurity, and conformity/registration duties depending on role and deployment context.

### How FaceSearch is intended to be used (and where risk/collision can arise)

FaceSearch, as designed in this repository:

- works **offline/local** (no online sources, no internet face database lookup),
- indexes **local images provided by officers** (e.g., forensic bit-copy extracts),
- performs face detection + embedding + similarity search (biometric identification / face comparison capability),
- is intended for **human-reviewed investigative leads**, not autonomous decisions.

Potential compliance considerations:

- **If used by/for law enforcement as a biometric identification system (including retrospective search over case images), it may fall under the high-risk AI category** (Annex III biometrics). That does **not** automatically mean “illegal”, but it means high-risk obligations and lawful-basis/procedural requirements may apply.
- **It must not be used for prohibited real-time remote biometric identification in publicly accessible spaces** (live public camera scanning) outside the strict legal framework.
- **It must not be used for prohibited biometric categorisation** (e.g., inferring sensitive attributes).
- **GDPR / national law still applies** (biometric data is sensitive/special-category personal data in many contexts). You need a lawful basis, necessity/proportionality, access controls, retention limits, and data-subject/process safeguards as required.
- **Human oversight is mandatory in practice:** officers must verify candidates; no adverse action should be taken solely on an automated match score.

### Practical safeguards recommended

- Use only for lawful, authorized cases and data sources.
- Restrict access (accounts, roles, case sharing, host access).
- Keep audit logs enabled and reviewed.
- Document purpose, data source, retention, and operating procedure.
- Validate performance on representative data (false positives/false negatives happen).
- Record human review decisions (who reviewed, what was confirmed).

---

## Limitations

- Face detection may miss faces (blur, angle, occlusion, low resolution, masks).
- Similarity scores are not identity proof.
- Poor-quality or very small images reduce accuracy.
- Preprocessing thresholds (e.g., minimum pixel count) must be chosen per case to avoid discarding relevant evidence.

## License / responsible use

- **Code (this repository, except model weights):** licensed under the [Apache License 2.0](LICENSE).
- **Model weights (`models/buffalo_l/*.onnx`):** third-party InsightFace `buffalo_l` pretrained weights, provided for **non-commercial research purposes only** (separate from the Apache-2.0 code license). See [`models/buffalo_l/MODEL-LICENSE.txt`](models/buffalo_l/MODEL-LICENSE.txt) and [`NOTICE`](NOTICE).

**Commercial use notice:** the bundled model weights are not licensed for commercial use. To use this project for commercial purposes, you must **train your own model** (or otherwise obtain/ use properly licensed replacement weights compatible with this pipeline) and ensure you have the required rights/licenses for that model; the Apache-2.0 license applies only to the code, not to the third-party InsightFace weights.

Use only in accordance with applicable law, internal authorization, and forensic procedures.
