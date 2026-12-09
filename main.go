package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strconv"
	"strings"

	"cloud.google.com/go/storage"
)

// Config holds runtime settings loaded from environment variables.
type Config struct {
	GCSBucketName   string
	GCSObjectPrefix string
	CacheControl    string
}

var (
	maxHeightAttrRegex    = regexp.MustCompile(`(\bmaxHeight\s*=\s*)(["'])(\d+)(["'])`)
	maxBandwidthAttrRegex = regexp.MustCompile(`(\bmaxBandwidth\s*=\s*)(["'])(\d+)(["'])`)
)

// ManifestFetcher abstracts reading a manifest from the origin (GCS in production, mock in tests).
type ManifestFetcher interface {
	Fetch(ctx context.Context, objectPath string) (content []byte, contentType string, err error)
}

// GCSManifestFetcher reads manifests from a private Google Cloud Storage bucket using ADC.
type GCSManifestFetcher struct {
	client       *storage.Client
	bucketName   string
	objectPrefix string
}

// Fetch downloads the requested object from the configured private GCS bucket.
func (f *GCSManifestFetcher) Fetch(ctx context.Context, requestPath string) ([]byte, string, error) {
	// Clean the path to prevent path traversal and strip leading slash for GCS object key.
	cleanPath := strings.TrimPrefix(path.Clean("/"+requestPath), "/")
	if f.objectPrefix != "" {
		prefix := strings.Trim(f.objectPrefix, "/")
		cleanPath = prefix + "/" + cleanPath
	}

	reader, err := f.client.Bucket(f.bucketName).Object(cleanPath).NewReader(ctx)
	if err != nil {
		return nil, "", err
	}
	defer reader.Close()

	data, err := io.ReadAll(reader)
	if err != nil {
		return nil, "", err
	}

	contentType := reader.Attrs.ContentType
	if contentType == "" && strings.HasSuffix(strings.ToLower(cleanPath), ".mpd") {
		contentType = "application/dash+xml"
	}
	return data, contentType, nil
}

// ManifestServer handles HTTP manifest requests and caps DASH video renditions by query parameters.
type ManifestServer struct {
	cfg     Config
	fetcher ManifestFetcher
}

// CapLimits holds optional upper bounds parsed from the request query string.
type CapLimits struct {
	MaxRes     int  // Caps video Representation `height` (e.g., maxres=720)
	HasMaxRes  bool
	MaxBitrate int  // Caps video Representation `bandwidth` in bps (e.g., maxbitrate=2500000)
	HasBitrate bool
}

func (c CapLimits) Active() bool {
	return c.HasMaxRes || c.HasBitrate
}

func getEnv(key, fallback string) string {
	if value, ok := os.LookupEnv(key); ok {
		return value
	}
	return fallback
}

func loadConfig() (Config, error) {
	bucketName := strings.TrimSpace(getEnv("GCS_BUCKET_NAME", ""))
	if bucketName == "" {
		return Config{}, errors.New("GCS_BUCKET_NAME environment variable is required")
	}

	return Config{
		GCSBucketName:   bucketName,
		GCSObjectPrefix: getEnv("GCS_OBJECT_PREFIX", ""),
		CacheControl:    getEnv("CACHE_CONTROL", "no-cache, no-store, must-revalidate"),
	}, nil
}

// extractCapLimits parses optional `maxres` (height) and `maxbitrate` (bandwidth in bps)
// query parameters from the incoming request URL.
func extractCapLimits(q url.Values) (CapLimits, error) {
	var limits CapLimits

	if raw := strings.TrimSpace(q.Get("maxres")); raw != "" {
		val, err := strconv.Atoi(raw)
		if err != nil || val <= 0 {
			return CapLimits{}, fmt.Errorf("invalid maxres value %q: must be a positive integer", raw)
		}
		limits.MaxRes = val
		limits.HasMaxRes = true
	}

	if raw := strings.TrimSpace(q.Get("maxbitrate")); raw != "" {
		val, err := strconv.Atoi(raw)
		if err != nil || val <= 0 {
			return CapLimits{}, fmt.Errorf("invalid maxbitrate value %q: must be a positive integer", raw)
		}
		limits.MaxBitrate = val
		limits.HasBitrate = true
	}

	return limits, nil
}

type xmlByteEdit struct {
	start       int64
	end         int64
	replacement []byte
}

// filterMPD removes video <Representation> (or video <AdaptationSet>) elements
// that exceed the requested maxres (height) and/or maxbitrate (bandwidth) caps,
// while preserving XML namespaces, DRM ContentProtection tags, audio/subtitle tracks, and formatting.
func filterMPD(mpd []byte, limits CapLimits) ([]byte, error) {
	if !limits.Active() {
		return mpd, nil
	}

	decoder := xml.NewDecoder(bytes.NewReader(mpd))
	var edits []xmlByteEdit

	type adaptationState struct {
		startTagStart    int64
		startTagEnd      int64
		isVideo          bool
		origMaxHeight    int
		hasMaxHeight     bool
		maxKeptHeight    int
		origMaxBandwidth int
		hasMaxBandwidth  bool
		maxKeptBandwidth int
		sawVideoRep      bool
	}
	var currentAS *adaptationState

	for {
		tokStart := decoder.InputOffset()
		tok, err := decoder.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("failed to parse MPD XML: %w", err)
		}
		tokEnd := decoder.InputOffset()

		switch elem := tok.(type) {
		case xml.StartElement:
			switch elem.Name.Local {
			case "AdaptationSet":
				asVideo := isVideoElement(elem.Attr)
				if limits.HasMaxRes {
					if h, ok := getIntAttr(elem.Attr, "height"); ok && h > limits.MaxRes {
						if err := decoder.Skip(); err != nil {
							return nil, fmt.Errorf("failed skipping AdaptationSet: %w", err)
						}
						edits = append(edits, xmlByteEdit{
							start: expandLeftWhitespace(mpd, tokStart),
							end:   expandRightNewline(mpd, decoder.InputOffset()),
						})
						continue
					}
				}

				maxH, hasMaxH := getIntAttr(elem.Attr, "maxHeight")
				maxBW, hasMaxBW := getIntAttr(elem.Attr, "maxBandwidth")
				currentAS = &adaptationState{
					startTagStart:    tokStart,
					startTagEnd:      tokEnd,
					isVideo:          asVideo,
					origMaxHeight:    maxH,
					hasMaxHeight:     hasMaxH,
					origMaxBandwidth: maxBW,
					hasMaxBandwidth:  hasMaxBW,
				}

			case "Representation":
				h, hasHeight := getIntAttr(elem.Attr, "height")
				bw, hasBW := getIntAttr(elem.Attr, "bandwidth")
				repIsVideo := hasHeight || isVideoElement(elem.Attr) || (currentAS != nil && currentAS.isVideo)

				if repIsVideo {
					if currentAS != nil {
						currentAS.sawVideoRep = true
					}
					exceedsRes := limits.HasMaxRes && hasHeight && h > limits.MaxRes
					exceedsBitrate := limits.HasBitrate && hasBW && bw > limits.MaxBitrate
					if exceedsRes || exceedsBitrate {
						if err := decoder.Skip(); err != nil {
							return nil, fmt.Errorf("failed skipping Representation: %w", err)
						}
						edits = append(edits, xmlByteEdit{
							start: expandLeftWhitespace(mpd, tokStart),
							end:   expandRightNewline(mpd, decoder.InputOffset()),
						})
						continue
					}
					if currentAS != nil {
						if hasHeight && h > currentAS.maxKeptHeight {
							currentAS.maxKeptHeight = h
						}
						if hasBW && bw > currentAS.maxKeptBandwidth {
							currentAS.maxKeptBandwidth = bw
						}
					}
				}
			}

		case xml.EndElement:
			if elem.Name.Local == "AdaptationSet" && currentAS != nil {
				origTag := mpd[currentAS.startTagStart:currentAS.startTagEnd]
				updatedTag := origTag

				if currentAS.hasMaxHeight && limits.HasMaxRes && currentAS.origMaxHeight > limits.MaxRes {
					newMaxHeight := limits.MaxRes
					if currentAS.sawVideoRep && currentAS.maxKeptHeight > 0 {
						newMaxHeight = currentAS.maxKeptHeight
					}
					updatedTag = maxHeightAttrRegex.ReplaceAll(
						updatedTag,
						[]byte(fmt.Sprintf("${1}${2}%d${4}", newMaxHeight)),
					)
				}

				if currentAS.hasMaxBandwidth && currentAS.sawVideoRep && currentAS.maxKeptBandwidth > 0 && currentAS.origMaxBandwidth > currentAS.maxKeptBandwidth {
					updatedTag = maxBandwidthAttrRegex.ReplaceAll(
						updatedTag,
						[]byte(fmt.Sprintf("${1}${2}%d${4}", currentAS.maxKeptBandwidth)),
					)
				}

				if !bytes.Equal(origTag, updatedTag) {
					edits = append(edits, xmlByteEdit{
						start:       currentAS.startTagStart,
						end:         currentAS.startTagEnd,
						replacement: updatedTag,
					})
				}
				currentAS = nil
			}
		}
	}

	if len(edits) == 0 {
		return mpd, nil
	}

	sortEdits(edits)

	var out bytes.Buffer
	out.Grow(len(mpd))
	var cursor int64
	for _, e := range edits {
		if e.start < cursor {
			continue
		}
		out.Write(mpd[cursor:e.start])
		if len(e.replacement) > 0 {
			out.Write(e.replacement)
		}
		cursor = e.end
	}
	out.Write(mpd[cursor:])
	return out.Bytes(), nil
}

func isVideoElement(attrs []xml.Attr) bool {
	for _, a := range attrs {
		switch a.Name.Local {
		case "contentType":
			if strings.EqualFold(strings.TrimSpace(a.Value), "video") {
				return true
			}
		case "mimeType":
			if strings.HasPrefix(strings.ToLower(strings.TrimSpace(a.Value)), "video/") {
				return true
			}
		case "height", "width":
			return true
		}
	}
	return false
}

func sortEdits(edits []xmlByteEdit) {
	for i := 1; i < len(edits); i++ {
		key := edits[i]
		j := i - 1
		for j >= 0 && edits[j].start > key.start {
			edits[j+1] = edits[j]
			j--
		}
		edits[j+1] = key
	}
}

func getIntAttr(attrs []xml.Attr, name string) (int, bool) {
	for _, a := range attrs {
		if a.Name.Local == name {
			v, err := strconv.Atoi(strings.TrimSpace(a.Value))
			if err == nil {
				return v, true
			}
		}
	}
	return 0, false
}

func expandLeftWhitespace(b []byte, offset int64) int64 {
	i := offset
	for i > 0 && (b[i-1] == ' ' || b[i-1] == '\t') {
		i--
	}
	if i == 0 || b[i-1] == '\n' || b[i-1] == '\r' {
		return i
	}
	return offset
}

func expandRightNewline(b []byte, offset int64) int64 {
	n := int64(len(b))
	if offset < n && b[offset] == '\r' {
		offset++
	}
	if offset < n && b[offset] == '\n' {
		offset++
	}
	return offset
}

// ServeHTTP handles incoming manifest requests, fetches from private GCS, and caps DASH renditions.
func (s *ManifestServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	requestPath := r.URL.Path
	if requestPath == "" || requestPath == "/" {
		http.Error(w, "Please specify a manifest path in the URL.", http.StatusBadRequest)
		return
	}

	// 1. Parse capping parameters from query string (`maxres` and/or `maxbitrate`).
	limits, err := extractCapLimits(r.URL.Query())
	if err != nil {
		log.Printf("Bad request for %s: %v", requestPath, err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	// 2. Fetch the manifest from the private GCS bucket origin.
	log.Printf("Fetching manifest gs://%s%s (maxres=%d, maxbitrate=%d)", s.cfg.GCSBucketName, requestPath, limits.MaxRes, limits.MaxBitrate)
	manifestBytes, contentType, err := s.fetcher.Fetch(r.Context(), requestPath)
	if err != nil {
		if errors.Is(err, storage.ErrObjectNotExist) {
			log.Printf("Manifest not found in GCS: %s", requestPath)
			http.Error(w, "Manifest not found", http.StatusNotFound)
			return
		}
		log.Printf("Error fetching manifest from GCS: %v", err)
		http.Error(w, "Error fetching manifest from origin", http.StatusBadGateway)
		return
	}

	// 3. Filter MPD video representations exceeding the requested cap(s).
	if limits.Active() && strings.HasSuffix(strings.ToLower(requestPath), ".mpd") {
		filteredBytes, err := filterMPD(manifestBytes, limits)
		if err != nil {
			log.Printf("Error filtering MPD: %v", err)
			http.Error(w, "Error parsing manifest", http.StatusInternalServerError)
			return
		}
		manifestBytes = filteredBytes
	}

	// 4. Serve the capped manifest without tokenization.
	if contentType == "" {
		contentType = "application/dash+xml"
	}
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Cache-Control", s.cfg.CacheControl)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(manifestBytes)
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("FATAL: Configuration error: %v", err)
	}

	ctx := context.Background()
	gcsClient, err := storage.NewClient(ctx)
	if err != nil {
		log.Fatalf("FATAL: Failed to create GCS client: %v", err)
	}
	defer gcsClient.Close()

	log.Printf(
		"Configuration loaded: Private GCS Bucket=[%s], Prefix=[%s]",
		cfg.GCSBucketName,
		cfg.GCSObjectPrefix,
	)

	server := &ManifestServer{
		cfg: cfg,
		fetcher: &GCSManifestFetcher{
			client:       gcsClient,
			bucketName:   cfg.GCSBucketName,
			objectPrefix: cfg.GCSObjectPrefix,
		},
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
		log.Printf("Defaulting to port %s", port)
	}

	http.Handle("/", server)

	log.Printf("Listening on port %s", port)
	if err := http.ListenAndServe(":"+port, nil); err != nil {
		log.Fatal(err)
	}
}
