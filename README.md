# DASH Bitrate & Resolution Capping with Anti-Tampering (Media CDN + Service Extensions + Cloud Run + Private GCS)

An end-to-end Google Cloud reference architecture for **secure, dynamic DASH (`.mpd`) bitrate/resolution capping** without modifying your media packaging pipeline:

1. **Google Cloud Media CDN (`REQUIRE_TOKENS`)** cryptographically verifies the signed token (`hdnts` / `hdnea`) at the edge.
2. **Service Extensions Wasm Plugin (`service-extension/`)** runs at the Media CDN edge to ensure the `maxres` query parameter strictly matches the `maxres` value embedded in the signed token's `Data` field—returning **`403 Forbidden`** immediately if tampered with or stripped.
3. **Cloud Run Go Service (`cloudrun/`)** fetches the `.mpd` manifest from a **private Google Cloud Storage (GCS) bucket** using Application Default Credentials (ADC), strips video `<Representation>` elements exceeding `maxres` and/or `maxbitrate` while preserving XML namespaces, DRM `<ContentProtection>` tags, and audio/subtitle tracks, and returns the capped manifest.

---

## Architecture

```text
Client / Player
   │
   │  GET /videos/manifest.mpd?maxres=720&country=in&hdnts=FullPath~Expires=...~Data=maxres=720,country=in~hmac=...
   ▼
Google Cloud Media CDN (EdgeCacheService)
   │  1. Validates signed token (`hdnts` / `hdnea`) via `REQUIRE_TOKENS`
   │  2. Invokes Service Extension Wasm plugin (`service-extension/`)
   │       ├─ query `maxres` != token `Data` `maxres`  ──▶  403 Forbidden (blocked at edge)
   │       └─ query `maxres` == token `Data` `maxres`  ──▶  Forward to origin (or serve from cache)
   ▼
Cloud Run (`cloudrun/`)
   │  3. Reads `.mpd` from Private GCS Bucket via Service Account (ADC)
   │  4. Removes video <Representation>s above `maxres` / `maxbitrate` (XML-safe)
   │  5. Returns capped `.mpd` manifest (200 OK)
   ▼
Private GCS Bucket (gs://<YOUR_PRIVATE_BUCKET>)
```

---

## Repository Structure

```text
.
├── cloudrun/                   # Cloud Run Go service (private GCS reader + XML-safe MPD capping)
│   ├── main.go
│   ├── main_test.go
│   ├── go.mod
│   ├── go.sum
│   ├── Procfile
│   └── README.md               # Detailed Cloud Run & GCS IAM documentation
│
├── service-extension/          # Media CDN Service Extension Proxy-Wasm plugin (Go 1.24 WASI reactor)
│   ├── main.go
│   ├── main_test.go
│   ├── go.mod
│   ├── go.sum
│   ├── Dockerfile              # Multi-stage Go 1.24 WASI reactor -> FROM scratch (/plugin.wasm)
│   └── README.md               # Detailed Service Extensions build & deploy documentation
│
├── .gitignore
└── README.md                   # End-to-end deployment guide (this file)
```

---

## End-to-End Deployment Guide

Replace placeholders (`<PROJECT_ID>`, `<PROJECT_NUMBER>`, `<REGION>`, `<YOUR_PRIVATE_BUCKET>`, `<ARTIFACT_REPO>`, `<EDGE_CACHE_SERVICE>`) with your values.

### Step 1: Grant Cloud Run Read Access to Your Private GCS Bucket

Create a dedicated least-privilege service account and assign **`roles/storage.objectViewer`** on the private GCS bucket:

```bash
gcloud iam service-accounts create dash-bitrate-cap-sa \
  --project=<PROJECT_ID> \
  --display-name="DASH Bitrate Cap Cloud Run SA"

gcloud storage buckets add-iam-policy-binding gs://<YOUR_PRIVATE_BUCKET> \
  --member="serviceAccount:dash-bitrate-cap-sa@<PROJECT_ID>.iam.gserviceaccount.com" \
  --role="roles/storage.objectViewer"
```

---

### Step 2: Deploy the Cloud Run Manifest Capping Service (`cloudrun/`)

You do **not** need to compile Go locally—Cloud Run builds from source automatically using `go.mod`, `go.sum`, and `Procfile`:

```bash
cd cloudrun

gcloud run deploy dash-bitrate-cap \
  --source=. \
  --region=<REGION> \
  --project=<PROJECT_ID> \
  --service-account=dash-bitrate-cap-sa@<PROJECT_ID>.iam.gserviceaccount.com \
  --allow-unauthenticated \
  --set-env-vars="GCS_BUCKET_NAME=<YOUR_PRIVATE_BUCKET>"
```

*(Optional env vars: `GCS_OBJECT_PREFIX` if manifests live under a subfolder, and `CACHE_CONTROL` to customize response caching.)*

Verify Cloud Run directly before wiring up Media CDN:

```bash
curl "https://<CLOUD_RUN_URL>/videos/manifest.mpd?maxres=720"
curl "https://<CLOUD_RUN_URL>/videos/manifest.mpd?maxbitrate=2500000"
```

> See [`cloudrun/README.md`](cloudrun/README.md) for all query parameters, environment variables, and troubleshooting tips.

---

### Step 3: Build & Deploy the Media CDN Service Extension (`service-extension/`)

1. **Create an Artifact Registry Docker repository** (if you don't already have one):

   ```bash
   gcloud artifacts repositories create <ARTIFACT_REPO> \
     --project=<PROJECT_ID> \
     --location=<REGION> \
     --repository-format=docker
   ```

2. **Build and push the Wasm OCI image via Cloud Build:**

   ```bash
   cd ../service-extension

   gcloud builds submit . \
     --project=<PROJECT_ID> \
     --tag=<REGION>-docker.pkg.dev/<PROJECT_ID>/<ARTIFACT_REPO>/maxres-guard-wasm:v1
   ```

3. **Create the `WasmPlugin` and `WasmAction`:**

   ```bash
   gcloud service-extensions wasm-plugins create maxres-guard \
     --project=<PROJECT_ID> \
     --location=global \
     --main-version=v1 \
     --image=<REGION>-docker.pkg.dev/<PROJECT_ID>/<ARTIFACT_REPO>/maxres-guard-wasm:v1 \
     --log-config=enable=True,sample-rate=1.0,min-log-level=WARN

   gcloud alpha service-extensions wasm-actions create maxres-guard-action \
     --project=<PROJECT_ID> \
     --location=global \
     --wasm-plugin=maxres-guard \
     --supported-events=REQUEST_HEADERS
   ```

> See [`service-extension/README.md`](service-extension/README.md) for details on how `x-client-request-url` works with Media CDN `REQUIRE_TOKENS` and how to roll out new plugin versions.

---

### Step 4: Configure Media CDN (`EdgeCacheOrigin` + `EdgeCacheService`)

1. Point a Media CDN `EdgeCacheOrigin` to your Cloud Run hostname (`<CLOUD_RUN_HOSTNAME>`).
2. Export your `EdgeCacheService`, attach `wasmAction` and `cacheKeyPolicy` on the `.mpd` manifest route, and re-import:

   ```bash
   gcloud edge-cache services export <EDGE_CACHE_SERVICE> \
     --project=<PROJECT_ID> \
     --location=global \
     --destination=edge-cache-service.yaml
   ```

   Update the `.mpd` route rule in `edge-cache-service.yaml`:

   ```yaml
   routeRules:
   - priority: '10'
     matchRules:
     - ignoreCase: true
       pathTemplateMatch: /**/manifest.mpd
     origin: projects/<PROJECT_NUMBER>/locations/global/edgeCacheOrigins/<CLOUD_RUN_ORIGIN>
     routeAction:
       wasmAction: projects/<PROJECT_NUMBER>/locations/global/wasmActions/maxres-guard-action
       cdnPolicy:
         cacheMode: FORCE_CACHE_ALL
         cacheKeyPolicy:
           includedQueryParameters:
           - maxres
           - maxbitrate
         signedRequestMode: REQUIRE_TOKENS
         signedRequestKeyset: projects/<PROJECT_ID>/locations/global/edgeCacheKeysets/<SHORT_KEYSET>
         signedTokenOptions:
           tokenQueryParameter: hdnts
           allowedSignatureAlgorithms:
           - HMAC_SHA_256
           - ED25519
   ```
   Note that we added maxres and/or maxbitrate query string parameter as cachekey to reduce latency and cost.
   Re-import the updated configuration:

   ```bash
   gcloud edge-cache services import <EDGE_CACHE_SERVICE> \
     --project=<PROJECT_ID> \
     --location=global \
     --source=edge-cache-service.yaml
   ```

> **Note:** Allow 2–5 minutes for Media CDN edge POPs to pick up new `WasmPlugin` or `EdgeCacheService` updates.

---

## Verification

1. **Valid signed URL** (`maxres=720` matches `Data=maxres=720`):
   ```bash
   curl -i "https://<MEDIA_CDN_DOMAIN>/videos/manifest.mpd?maxres=720&country=in&hdnts=FullPath~Expires=<EXP>~Data=maxres=720,country=in~hmac=<VALID_HMAC>"
   ```
   **Expected:** `HTTP/2 200` with video `<Representation>` elements capped to `height <= 720`.

2. **Tampered query parameter** (`maxres=1080` while `Data=maxres=720`):
   ```bash
   curl -i "https://<MEDIA_CDN_DOMAIN>/videos/manifest.mpd?maxres=1080&country=in&hdnts=FullPath~Expires=<EXP>~Data=maxres=720,country=in~hmac=<VALID_HMAC>"
   ```
   **Expected:** `HTTP/2 403` (`Forbidden: maxres parameter mismatch`).

3. **Stripped `maxres` query parameter** (omitted while `Data=maxres=720`):
   ```bash
   curl -i "https://<MEDIA_CDN_DOMAIN>/videos/manifest.mpd?country=in&hdnts=FullPath~Expires=<EXP>~Data=maxres=720,country=in~hmac=<VALID_HMAC>"
   ```
   **Expected:** `HTTP/2 403` (`Forbidden: maxres parameter mismatch`).

---

## Running Unit Tests Locally

```bash
# Test Cloud Run service
(cd cloudrun && go test -v ./...)

# Test Service Extension Wasm plugin
(cd service-extension && go test -v ./...)
```
