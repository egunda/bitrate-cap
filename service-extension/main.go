package main

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/proxy-wasm/proxy-wasm-go-sdk/proxywasm"
	"github.com/proxy-wasm/proxy-wasm-go-sdk/proxywasm/types"
)

// Supported Media CDN signed token query parameter names.
var tokenQueryParams = []string{"hdnts", "hdnea", "hdntl", "edge-cache-token"}

func main() {}

func init() {
	proxywasm.SetVMContext(&vmContext{})
}

type vmContext struct {
	types.DefaultVMContext
}

type pluginContext struct {
	types.DefaultPluginContext
}

type httpContext struct {
	types.DefaultHttpContext
}

func (*vmContext) NewPluginContext(uint32) types.PluginContext {
	return &pluginContext{}
}

func (*pluginContext) NewHttpContext(uint32) types.HttpContext {
	return &httpContext{}
}

// OnHttpRequestHeaders inspects the incoming request URL at the Media CDN edge.
//
// When Media CDN's built-in `signedRequestMode: REQUIRE_TOKENS` runs before this
// WasmAction, Media CDN validates and strips the token query parameter (e.g. `hdnts`)
// from `:path`, while preserving the original client URL in `x-client-request-url`.
// We prefer `x-client-request-url` when present and fall back to `:path`.
func (ctx *httpContext) OnHttpRequestHeaders(numHeaders int, endOfStream bool) types.Action {
	rawURL, err := proxywasm.GetHttpRequestHeader("x-client-request-url")
	if err != nil || rawURL == "" {
		rawURL, err = proxywasm.GetHttpRequestHeader(":path")
		if err != nil {
			proxywasm.LogErrorf("failed to read :path header: %v", err)
			return rejectForbidden("Forbidden: missing request path")
		}
	}

	if err := validateMaxRes(rawURL); err != nil {
		proxywasm.LogWarnf("blocked request %q: %v", rawURL, err)
		return rejectForbidden("Forbidden: maxres parameter mismatch")
	}

	return types.ActionContinue
}

func rejectForbidden(msg string) types.Action {
	if err := proxywasm.SendHttpResponse(
		403,
		[][2]string{
			{"content-type", "text/plain; charset=utf-8"},
			{"cache-control", "no-store"},
		},
		[]byte(msg),
		-1,
	); err != nil {
		proxywasm.LogErrorf("failed to send 403 response: %v", err)
	}
	return types.ActionPause
}

// validateMaxRes verifies that the `maxres` query parameter matches the `maxres`
// key inside the signed token's `Data=` field.
// Accepts either a full URL (from `x-client-request-url`) or a relative `:path`.
func validateMaxRes(rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("malformed request URL: %w", err)
	}

	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return fmt.Errorf("malformed query string: %w", err)
	}

	// Reject duplicate `maxres` query parameters (prevents HTTP parameter pollution).
	maxResValues := query["maxres"]
	if len(maxResValues) > 1 {
		return errors.New("multiple maxres query parameters are not allowed")
	}

	queryMaxRes := ""
	if len(maxResValues) == 1 {
		queryMaxRes = strings.TrimSpace(maxResValues[0])
	}

	// Extract `maxres` from whichever signed token parameter is present (`hdnts`, `hdnea`, `hdntl`, `edge-cache-token`).
	dataMaxRes := ""
	foundToken := false
	for _, paramName := range tokenQueryParams {
		vals := query[paramName]
		if len(vals) > 1 {
			return fmt.Errorf("multiple %s query parameters are not allowed", paramName)
		}
		if len(vals) == 1 {
			if foundToken {
				return errors.New("multiple token query parameters are not allowed")
			}
			foundToken = true
			dataMaxRes = extractMaxResFromToken(vals[0])
		}
	}

	// If neither is present (e.g., segment requests without maxres), allow through.
	// If either is present, both must be present and strictly equal.
	if queryMaxRes != dataMaxRes {
		return fmt.Errorf("maxres mismatch: query=%q, token Data=%q", queryMaxRes, dataMaxRes)
	}

	return nil
}

// extractMaxResFromToken parses a Media CDN token such as:
//
//	FullPath~Expires=1796965185~Data=maxres=720,country=in~hmac=...
//
// and returns the value of `maxres` from the `Data=` segment (or "" if absent).
func extractMaxResFromToken(token string) string {
	for _, field := range strings.Split(token, "~") {
		key, val, ok := strings.Cut(field, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "data") {
			continue
		}
		for _, kv := range strings.Split(val, ",") {
			dk, dv, ok := strings.Cut(kv, "=")
			if ok && strings.EqualFold(strings.TrimSpace(dk), "maxres") {
				return strings.TrimSpace(dv)
			}
		}
	}
	return ""
}
