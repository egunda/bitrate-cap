package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"cloud.google.com/go/storage"
)

type mockFetcher struct {
	content     []byte
	contentType string
	err         error
	lastPath    string
}

func (m *mockFetcher) Fetch(_ context.Context, objectPath string) ([]byte, string, error) {
	m.lastPath = objectPath
	return m.content, m.contentType, m.err
}

const sampleMPD = `<?xml version="1.0" encoding="UTF-8"?>
<MPD xmlns="urn:mpeg:dash:schema:mpd:2011" xmlns:cenc="urn:mpeg:cenc:2013" type="static" mediaPresentationDuration="PT10M0S">
  <Period id="0">
    <AdaptationSet id="1" mimeType="video/mp4" contentType="video" maxWidth="3840" maxHeight="2160" maxBandwidth="12000000" par="16:9">
      <ContentProtection schemeIdUri="urn:mpeg:dash:mp4protection:2011" value="cenc" cenc:default_KID="12345678-1234-1234-1234-1234567890ab"/>
      <Representation id="v360" bandwidth="800000" width="640" height="360">
        <BaseURL>video_360p.mp4</BaseURL>
      </Representation>
      <Representation id="v720" bandwidth="2500000" width="1280" height="720">
        <SegmentTemplate initialization="init_720p.m4s" media="seg_720p_$Number$.m4s" startNumber="1"/>
      </Representation>
      <Representation id="v1080" bandwidth="5000000" width="1920" height="1080">
        <SegmentTemplate initialization="init_1080p.m4s" media="seg_1080p_$Number$.m4s" startNumber="1"/>
      </Representation>
      <Representation id="v2160" bandwidth="12000000" width="3840" height="2160"/>
    </AdaptationSet>
    <AdaptationSet id="2" mimeType="audio/mp4" contentType="audio" lang="en">
      <Representation id="a128" bandwidth="128000" audioSamplingRate="48000">
        <BaseURL>audio_en.m4s</BaseURL>
      </Representation>
    </AdaptationSet>
  </Period>
</MPD>
`

func newTestServer(fetcher ManifestFetcher) *ManifestServer {
	return &ManifestServer{
		cfg: Config{
			GCSBucketName: "my-private-bucket",
			CacheControl:  "no-cache, no-store, must-revalidate",
		},
		fetcher: fetcher,
	}
}

func assertValidXML(t *testing.T, body []byte) {
	t.Helper()
	dec := xml.NewDecoder(bytes.NewReader(body))
	for {
		_, err := dec.Token()
		if err == io.EOF {
			return
		}
		if err != nil {
			t.Fatalf("output is not valid XML: %v\nBody:\n%s", err, string(body))
		}
	}
}

func TestServeHTTP_MaxBitrateCap(t *testing.T) {
	fetcher := &mockFetcher{
		content:     []byte(sampleMPD),
		contentType: "application/dash+xml",
	}
	srv := newTestServer(fetcher)

	req := httptest.NewRequest(http.MethodGet, "/episodes6/283288_hd.mpd?maxbitrate=2500000&country=in", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d: %s", rec.Code, rec.Body.String())
	}

	out := rec.Body.String()
	assertValidXML(t, rec.Body.Bytes())

	// Kept representations (<= 2500000 bps), audio, DRM, and untokenized URLs
	for _, mustContain := range []string{
		`id="v360"`,
		`id="v720"`,
		`id="a128"`,
		`maxBandwidth="2500000"`,
		`<BaseURL>video_360p.mp4</BaseURL>`,
		`media="seg_720p_$Number$.m4s"`,
		`cenc:default_KID="12345678-1234-1234-1234-1234567890ab"`,
	} {
		if !strings.Contains(out, mustContain) {
			t.Errorf("expected output to contain %q, got:\n%s", mustContain, out)
		}
	}

	// Removed representations (> 2500000 bps) and no tokens appended
	for _, mustNotContain := range []string{
		`id="v1080"`,
		`id="v2160"`,
		`Signature=`,
		`KeyName=`,
	} {
		if strings.Contains(out, mustNotContain) {
			t.Errorf("expected output NOT to contain %q, got:\n%s", mustNotContain, out)
		}
	}
}

func TestServeHTTP_MaxResCap(t *testing.T) {
	fetcher := &mockFetcher{
		content:     []byte(sampleMPD),
		contentType: "application/dash+xml",
	}
	srv := newTestServer(fetcher)

	req := httptest.NewRequest(http.MethodGet, "/episodes6/283288_hd.mpd?maxres=720", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	out := rec.Body.String()
	assertValidXML(t, rec.Body.Bytes())

	if !strings.Contains(out, `id="v360"`) || !strings.Contains(out, `id="v720"`) || !strings.Contains(out, `maxHeight="720"`) || !strings.Contains(out, `maxBandwidth="2500000"`) {
		t.Errorf("expected v360, v720, and updated maxHeight/maxBandwidth, got:\n%s", out)
	}
	if strings.Contains(out, `id="v1080"`) || strings.Contains(out, `id="v2160"`) {
		t.Errorf("expected v1080 and v2160 to be removed, got:\n%s", out)
	}
}

func TestServeHTTP_CombinedMaxResAndMaxBitrate(t *testing.T) {
	fetcher := &mockFetcher{
		content:     []byte(sampleMPD),
		contentType: "application/dash+xml",
	}
	srv := newTestServer(fetcher)

	// maxres=1080 allows 720p/1080p, but maxbitrate=1000000 further caps to 360p (800kbps).
	req := httptest.NewRequest(http.MethodGet, "/episodes6/283288_hd.mpd?maxres=1080&maxbitrate=1000000", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	out := rec.Body.String()
	assertValidXML(t, rec.Body.Bytes())

	if !strings.Contains(out, `id="v360"`) || !strings.Contains(out, `id="a128"`) {
		t.Errorf("expected v360 and audio to remain, got:\n%s", out)
	}
	for _, removed := range []string{`id="v720"`, `id="v1080"`, `id="v2160"`} {
		if strings.Contains(out, removed) {
			t.Errorf("expected %s to be removed, got:\n%s", removed, out)
		}
	}
}

func TestServeHTTP_NoCapParams_ReturnsOriginal(t *testing.T) {
	fetcher := &mockFetcher{
		content:     []byte(sampleMPD),
		contentType: "application/dash+xml",
	}
	srv := newTestServer(fetcher)

	req := httptest.NewRequest(http.MethodGet, "/episodes6/283288_hd.mpd", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200 OK, got %d", rec.Code)
	}
	if rec.Body.String() != sampleMPD {
		t.Errorf("expected unmodified manifest when no cap query params are provided")
	}
}

func TestServeHTTP_InvalidParams_Returns400(t *testing.T) {
	srv := newTestServer(&mockFetcher{content: []byte(sampleMPD)})

	for _, url := range []string{
		"/episodes6/283288_hd.mpd?maxbitrate=abc",
		"/episodes6/283288_hd.mpd?maxbitrate=0",
		"/episodes6/283288_hd.mpd?maxres=-720",
	} {
		req := httptest.NewRequest(http.MethodGet, url, nil)
		rec := httptest.NewRecorder()
		srv.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("expected 400 for %s, got %d", url, rec.Code)
		}
	}
}

func TestServeHTTP_ObjectNotFound_Returns404(t *testing.T) {
	srv := newTestServer(&mockFetcher{err: storage.ErrObjectNotExist})

	req := httptest.NewRequest(http.MethodGet, "/episodes6/missing.mpd?maxbitrate=2500000", nil)
	rec := httptest.NewRecorder()
	srv.ServeHTTP(rec, req)

	if rec.Code != http.StatusNotFound {
		t.Fatalf("expected 404 Not Found, got %d", rec.Code)
	}
}
