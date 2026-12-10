package source

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

const (
	defaultMetadataLimit  int64 = 4 << 20
	registryMetadataLimit int64 = 32 << 20
	targetMetadataLimit   int64 = 1 << 20
	maxCachedETagBytes          = 512
)

// httpCache is a disposable on-disk ETag cache for public metadata endpoints.
// It always revalidates with If-None-Match, never stores credentials, and
// silently falls back to uncached GETs on any read, write, or corruption error.
type httpCache struct {
	dir string
}

func defaultHTTPCache() *httpCache {
	base, err := os.UserCacheDir()
	if err != nil || base == "" {
		return nil
	}
	return &httpCache{dir: filepath.Join(base, "plugman", "http-cache")}
}

func newHTTPCache(dir string) *httpCache {
	if dir == "" {
		return nil
	}
	return &httpCache{dir: dir}
}

func (c *httpCache) keyPaths(endpoint string) (bodyPath, etagPath string) {
	sum := sha256.Sum256([]byte(endpoint))
	key := hex.EncodeToString(sum[:])
	return filepath.Join(c.dir, key+".body"), filepath.Join(c.dir, key+".etag")
}

func (c *httpCache) load(endpoint string, maxBytes int64) (etag string, body []byte, ok bool) {
	if c == nil || c.dir == "" {
		return "", nil, false
	}
	bodyPath, etagPath := c.keyPaths(endpoint)
	etagBytes, err := readRegularLimited(etagPath, maxCachedETagBytes)
	if err != nil {
		return "", nil, false
	}
	etag = strings.TrimSpace(string(etagBytes))
	if etag == "" || strings.ContainsAny(etag, "\r\n") {
		return "", nil, false
	}
	body, err = readRegularLimited(bodyPath, maxBytes)
	if err != nil || len(body) == 0 {
		return "", nil, false
	}
	return etag, body, true
}

func (c *httpCache) store(endpoint, etag string, body []byte) {
	if c == nil || c.dir == "" {
		return
	}
	etag = strings.TrimSpace(etag)
	if etag == "" || len(etag) > maxCachedETagBytes || strings.ContainsAny(etag, "\r\n") || len(body) == 0 {
		return
	}
	if err := os.MkdirAll(c.dir, 0o700); err != nil {
		return
	}
	bodyPath, etagPath := c.keyPaths(endpoint)
	if err := writeAtomicCacheFile(bodyPath, body); err != nil {
		return
	}
	_ = writeAtomicCacheFile(etagPath, []byte(etag))
}

func readRegularLimited(path string, maxBytes int64) ([]byte, error) {
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > maxBytes {
		return nil, os.ErrInvalid
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, maxBytes+1))
	if err != nil || int64(len(data)) > maxBytes {
		return nil, os.ErrInvalid
	}
	return data, nil
}

func writeAtomicCacheFile(path string, data []byte) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".plugman-cache-")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func decodeStrictJSON(data []byte, destination any, operation string) error {
	decoder := json.NewDecoder(bytes.NewReader(data))
	if err := decoder.Decode(destination); err != nil {
		return malformed(operation, "release service returned malformed JSON", err)
	}
	if err := ensureJSONEOF(decoder); err != nil {
		return malformed(operation, "release service returned trailing JSON data", err)
	}
	return nil
}

func fetchCachedJSON(ctx context.Context, client HTTPDoer, cache *httpCache, operation, endpoint string, maxBytes int64, destination any) error {
	etag, cachedBody, hasCached := cache.load(endpoint, maxBytes)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return malformed(operation, "invalid metadata URL", err)
	}
	request.Header.Set("Accept", "application/vnd.github+json, application/json")
	if hasCached {
		request.Header.Set("If-None-Match", etag)
	}
	response, err := getMetadata(client, request, operation)
	if err != nil {
		return err
	}
	defer response.Body.Close()

	if response.StatusCode == http.StatusNotModified && hasCached {
		if err := decodeStrictJSON(cachedBody, destination, operation); err == nil {
			return nil
		}
		// Cached bytes were corrupt; fall back to an unconditional fresh GET.
		return fetchUncachedJSON(ctx, client, cache, operation, endpoint, maxBytes, destination)
	}

	return handleMetadataResponse(response, cache, operation, endpoint, maxBytes, destination)
}

func fetchUncachedJSON(ctx context.Context, client HTTPDoer, cache *httpCache, operation, endpoint string, maxBytes int64, destination any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return malformed(operation, "invalid metadata URL", err)
	}
	request.Header.Set("Accept", "application/vnd.github+json, application/json")
	response, err := getMetadata(client, request, operation)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	return handleMetadataResponse(response, cache, operation, endpoint, maxBytes, destination)
}

func handleMetadataResponse(response *http.Response, cache *httpCache, operation, endpoint string, maxBytes int64, destination any) error {
	if response.StatusCode == http.StatusTooManyRequests || (response.StatusCode == http.StatusForbidden && response.Header.Get("X-RateLimit-Remaining") == "0") {
		return &Error{Code: ErrorRateLimited, Operation: operation, URL: endpoint, StatusCode: response.StatusCode, Message: "release service rate limit exceeded"}
	}
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		return &Error{Code: ErrorUpstreamFailure, Operation: operation, URL: endpoint, StatusCode: response.StatusCode, Message: fmt.Sprintf("release service returned HTTP %d", response.StatusCode)}
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxBytes+1))
	if err != nil {
		return &Error{Code: ErrorTransportFailure, Operation: operation, URL: endpoint, Message: "release service read failed", Err: err}
	}
	if int64(len(data)) > maxBytes {
		return malformed(operation, fmt.Sprintf("release service response exceeded %d bytes", maxBytes), nil)
	}
	if err := decodeStrictJSON(data, destination, operation); err != nil {
		return err
	}
	if cache != nil {
		if etag := response.Header.Get("ETag"); etag != "" {
			cache.store(endpoint, etag, data)
		}
	}
	return nil
}
