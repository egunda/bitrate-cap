# DASH Manifest Bitrate & Resolution Capping Service (Cloud Run + Private GCS)

A lightweight, high-performance Go service designed for **Google Cloud Run** that fetches DASH (`.mpd`) manifests from a **private Google Cloud Storage (GCS) bucket** and dynamically caps video renditions based on incoming query string parameters (`maxbitrate` and/or `maxres`).

---

## Features

- **Private GCS Bucket Origin**: Authenticates automatically via Cloud Run's attached Service Account using Application Default Credentials (ADC) — no static keys required.
- **Bitrate Capping (`maxbitrate`)**: Drops video `<Representation>` entries whose `bandwidth` (in bps) exceeds `maxbitrate`, and updates `maxBandwidth` on `<AdaptationSet>`.
- **Resolution Capping (`maxres`)**: Drops video `<Representation>` (or `<AdaptationSet>`) entries whose `height` exceeds `maxres`, and updates `maxHeight` on `<AdaptationSet>`.
- **XML-Safe Filtering**: Uses `encoding/xml` streaming with exact byte-offset slicing so XML namespaces (`xmlns:cenc`, `cenc:default_KID`, etc.), DRM `<ContentProtection>` tags, audio/subtitle tracks, comments, and formatting are preserved verbatim.
- **Passthrough When Uncapped**: If neither `maxbitrate` nor `maxres` is provided, the manifest is served as-is from GCS.

---

## Architecture

```text
Player / Media CDN
   │
   │  GET /episodes6/283288_hd.mpd?maxbitrate=2500000
   │  (or ?maxres=720)
   ▼
Cloud Run (Go Service)
   │  1. Parses `maxbitrate` / `maxres` query parameters
   │  2. Fetches object from private GCS bucket via ADC
   │  3. Strips video <Representation>s above the cap
   │  4. Returns valid, capped MPD XML
   ▼
Private GCS Bucket (gs://<YOUR_PRIVATE_BUCKET>)
```

---

## Query Parameters

| Parameter | Type | Description | Example |
| :--- | :--- | :--- | :--- |
| `maxbitrate` | Positive integer (bps) | Keeps only video `<Representation>` elements with `bandwidth <= maxbitrate`. | `?maxbitrate=2500000` |
| `maxres` | Positive integer (px) | Keeps only video `<Representation>` elements with `height <= maxres`. | `?maxres=720` |

- **Combined usage**: You can pass both `?maxres=1080&maxbitrate=2500000`; both caps are enforced together.
- **Non-video tracks**: Audio and subtitle `<AdaptationSet>` elements are never removed.
- **Error handling**:
  - `400 Bad Request` — Missing manifest path or invalid (non-numeric / `<= 0`) `maxbitrate` or `maxres`.
  - `404 Not Found` — Requested manifest object does not exist in the GCS bucket.
  - `502 Bad Gateway` — Error reading from GCS.

---

## Environment Variables

| Variable | Required | Default | Description |
| :--- | :--- | :--- | :--- |
| `GCS_BUCKET_NAME` | **Yes** | — | Name of the private GCS bucket (without `gs://`). |
| `GCS_OBJECT_PREFIX` | No | `""` | Optional folder prefix inside the bucket (e.g., `vod/manifests`). |
| `CACHE_CONTROL` | No | `no-cache, no-store, must-revalidate` | `Cache-Control` response header sent with the manifest. |
| `PORT` | No | `8080` | HTTP listen port (automatically injected by Cloud Run). |

---

## Prerequisites & IAM Setup

1. **Create a dedicated Cloud Run runtime Service Account** (recommended for least privilege):

   ```bash
   gcloud iam service-accounts create dash-bitrate-cap-sa \
     --project=<PROJECT_ID> \
     --display-name="DASH Bitrate Cap Cloud Run SA"
   ```

2. **Grant `roles/storage.objectViewer` on your private GCS bucket**:

   This is the minimum IAM role required for Cloud Run to read manifest objects from a private bucket.

   ```bash
   gcloud storage buckets add-iam-policy-binding gs://<YOUR_PRIVATE_BUCKET> \
     --member="serviceAccount:dash-bitrate-cap-sa@<PROJECT_ID>.iam.gserviceaccount.com" \
     --role="roles/storage.objectViewer"
   ```

---

## Preparing Files Before Deploying

You do **not** need to compile the Go binary locally before deploying—Cloud Run uses Cloud Build + Buildpacks to fetch dependencies and compile automatically from source.

Make sure your deploy directory contains `main.go`, `go.mod`, `go.sum`, and `Procfile`:

1. **Create `go.mod` and generate `go.sum`** (required so Cloud Buildpacks downloads `cloud.google.com/go/storage` instead of falling back to legacy GOPATH mode):

   Either run:
   ```bash
   go mod init example.com/tokenizer
   go mod tidy
   ```

   Or create `go.mod` manually with the following content and then run `go mod tidy` (which automatically populates indirect dependencies and generates `go.sum`):

   ```go
   module example.com/tokenizer

   go 1.22

   require cloud.google.com/go/storage v1.43.0
   ```

2. **Create `Procfile` manually** (capital `P`, no file extension):

   ```bash
   echo "web: main" > Procfile
   ```

   *(Note: For a standard Go `package main` app with `go.mod`, Cloud Buildpacks can also auto-detect the entrypoint without a `Procfile`, but including it keeps the startup command explicit.)*

3. **Check `.gcloudignore`** (if present) to ensure `go.mod` and `go.sum` are **not** ignored.

---

## Deploying to Cloud Run

Deploy directly from source in this directory:

```bash
gcloud run deploy dash-bitrate-cap \
  --source=. \
  --region=us-central1 \
  --project=<PROJECT_ID> \
  --service-account=dash-bitrate-cap-sa@<PROJECT_ID>.iam.gserviceaccount.com \
  --allow-unauthenticated \
  --set-env-vars="GCS_BUCKET_NAME=<YOUR_PRIVATE_BUCKET>"
```

To also set an optional prefix or custom cache header:

```bash
gcloud run deploy dash-bitrate-cap \
  --source=. \
  --region=us-central1 \
  --project=<PROJECT_ID> \
  --service-account=dash-bitrate-cap-sa@<PROJECT_ID>.iam.gserviceaccount.com \
  --allow-unauthenticated \
  --set-env-vars="GCS_BUCKET_NAME=<YOUR_PRIVATE_BUCKET>,GCS_OBJECT_PREFIX=manifests,CACHE_CONTROL=public,max-age=60"
```

---

## Troubleshooting Build Errors

- **`cannot find package "cloud.google.com/go/storage" in any of ... ($GOPATH)`** or **`"go get" has been skipped ... legacy GOPATH mode`**:
  - Verify `go.mod` and `go.sum` exist in the same directory you passed to `--source=.` and are not excluded by `.gcloudignore`. Run `go mod tidy` and re-deploy.

---

## Example Requests

```bash
# Cap video bitrate at 2.5 Mbps (2,500,000 bps)
curl "https://<CLOUD_RUN_URL>/episodes6/283288_hd.mpd?maxbitrate=2500000"

# Cap video resolution at 720p
curl "https://<CLOUD_RUN_URL>/episodes6/283288_hd.mpd?maxres=720"

# Cap both resolution and bitrate
curl "https://<CLOUD_RUN_URL>/episodes6/283288_hd.mpd?maxres=720&maxbitrate=2000000"

# No cap (returns original manifest from GCS)
curl "https://<CLOUD_RUN_URL>/episodes6/283288_hd.mpd"
```

### Before vs. After (`?maxbitrate=2500000`)

**Origin MPD (in private GCS):**
```xml
<AdaptationSet id="1" mimeType="video/mp4" contentType="video" maxHeight="2160" maxBandwidth="12000000">
  <Representation id="v360" bandwidth="800000" width="640" height="360">...</Representation>
  <Representation id="v720" bandwidth="2500000" width="1280" height="720">...</Representation>
  <Representation id="v1080" bandwidth="5000000" width="1920" height="1080">...</Representation>
  <Representation id="v2160" bandwidth="12000000" width="3840" height="2160">...</Representation>
</AdaptationSet>
```

**Served MPD:**
```xml
<AdaptationSet id="1" mimeType="video/mp4" contentType="video" maxHeight="2160" maxBandwidth="2500000">
  <Representation id="v360" bandwidth="800000" width="640" height="360">...</Representation>
  <Representation id="v720" bandwidth="2500000" width="1280" height="720">...</Representation>
</AdaptationSet>
```

---

## Media CDN Integration Notes

When placing **Google Cloud Media CDN** (`EdgeCacheService`) in front of this Cloud Run service:

1. **Forward query parameters**: Ensure your Media CDN route forwards `maxbitrate` and/or `maxres` to the Cloud Run origin.
2. **Cache key isolation**: If you enable CDN caching for `.mpd` responses, include `maxbitrate` and `maxres` in `cacheKeyPolicy.includedQueryParameters` so Media CDN caches each capped manifest variant separately rather than serving a 720p manifest to a 1080p request.

---

## Local Development & Testing

### Prerequisites
- Go 1.22+

### Run Unit Tests
```bash
go test -v ./...
```

### Run Locally Against a GCS Bucket
Authenticate with ADC locally and start the server:

```bash
gcloud auth application-default login
export GCS_BUCKET_NAME="<YOUR_PRIVATE_BUCKET>"
go run .
```

Then test locally:
```bash
curl "http://localhost:8080/episodes6/283288_hd.mpd?maxbitrate=2500000"
```

---

## Project Structure

```text
.
├── main.go        # Cloud Run HTTP server, private GCS reader, and XML-safe MPD filter
├── main_test.go   # Unit tests for bitrate/resolution capping, XML validity, and error cases
├── go.mod         # Go module definition (cloud.google.com/go/storage)
├── go.sum         # Dependency checksums
├── Procfile       # Cloud Run buildpack entrypoint
└── README.md      # Project documentation
```
