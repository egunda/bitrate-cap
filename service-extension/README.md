# Media CDN Service Extension — `maxres` Anti-Tampering Wasm Plugin (Go)

A **Proxy-Wasm** plugin written in Go (compiled as a **Go 1.24+ WASI reactor**) for **Google Cloud Media CDN Service Extensions**.

It runs at the Media CDN edge on `REQUEST_HEADERS` after Media CDN's built-in `signedRequestMode: REQUIRE_TOKENS` validation, preventing clients from tampering with or stripping the `maxres` query parameter to unlock higher bitrates/resolutions than authorized inside their signed token's `Data` field.

---

## How It Works

When Media CDN validates a signed token (e.g., `hdnts`, `hdnea`, `hdntl`, or `edge-cache-token`) via `REQUIRE_TOKENS`, Media CDN strips the token query parameter from `:path` and preserves the full original client URL in the `x-client-request-url` header.

For an incoming request such as:

```text
https://media.example.com/videos/manifest.mpd?maxres=720&country=in&hdnts=FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=<SIGNATURE>
```

1. Reads `x-client-request-url` (falling back to `:path` if not present).
2. Extracts `maxres` from the URL query string.
3. Extracts `maxres` from the `Data=` field inside the signed token (`hdnts`, `hdnea`, `hdntl`, or `edge-cache-token`).
4. **Enforces strict equality**:
   - `query maxres == token Data maxres` → `ActionContinue` (allowed)
   - `query maxres != token Data maxres` (tampered value, stripped `maxres`, or missing token `Data`) → **`403 Forbidden`** (`ActionPause`)
   - Duplicate `maxres` or token query parameters (HTTP parameter pollution) → **`403 Forbidden`** (`ActionPause`)
   - Neither present (e.g., `.m4s` segment requests) → `ActionContinue`

> **Important Compiler Note:** `github.com/proxy-wasm/proxy-wasm-go-sdk` targets **upstream Go 1.24+** WASI reactors (`GOOS=wasip1 GOARCH=wasm go build -buildmode=c-shared -o /plugin.wasm main.go`), **not** TinyGo `-target=wasi`. The included `Dockerfile` handles this automatically.

---

## Local Unit Testing

```bash
go mod tidy
go test -v ./...
```

---

## Build & Push Wasm Image to Artifact Registry

1. **Create an Artifact Registry Docker repository** (one-time setup):

   ```bash
   gcloud artifacts repositories create <ARTIFACT_REPO> \
     --project=<PROJECT_ID> \
     --location=<REGION> \
     --repository-format=docker
   ```

2. **Build and push the Wasm OCI image using Cloud Build:**

   ```bash
   gcloud builds submit . \
     --project=<PROJECT_ID> \
     --tag=<REGION>-docker.pkg.dev/<PROJECT_ID>/<ARTIFACT_REPO>/maxres-guard-wasm:v1
   ```

---

## Deploy to Media CDN via Service Extensions

1. **Create the `WasmPlugin` resource:**

   ```bash
   gcloud service-extensions wasm-plugins create maxres-guard \
     --project=<PROJECT_ID> \
     --location=global \
     --main-version=v1 \
     --image=<REGION>-docker.pkg.dev/<PROJECT_ID>/<ARTIFACT_REPO>/maxres-guard-wasm:v1 \
     --log-config=enable=True,sample-rate=1.0,min-log-level=WARN
   ```

   To roll out a new version later (e.g. `v2`):

   ```bash
   gcloud service-extensions wasm-plugins update maxres-guard \
     --project=<PROJECT_ID> \
     --location=global \
     --main-version=v2 \
     --image=<REGION>-docker.pkg.dev/<PROJECT_ID>/<ARTIFACT_REPO>/maxres-guard-wasm:v2
   ```

2. **Create a `WasmAction` referencing the plugin:**

   ```bash
   gcloud alpha service-extensions wasm-actions create maxres-guard-action \
     --project=<PROJECT_ID> \
     --location=global \
     --wasm-plugin=maxres-guard \
     --supported-events=REQUEST_HEADERS
   ```

3. **Attach `wasmAction` to your Media CDN `EdgeCacheService` manifest route:**

   Export your service YAML (`gcloud edge-cache services export`), add `wasmAction` under the `.mpd` route's `routeAction`, and re-import (`gcloud edge-cache services import`):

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
