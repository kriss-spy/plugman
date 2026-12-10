package source

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
)

func TestOfficialRegistryETagCacheHitAndRevalidation(t *testing.T) {
	var gets atomic.Int32
	var hits304 atomic.Int32
	const etag = `"registry-v1"`
	const payload = `[{"id":"dataview","name":"Dataview","author":"blacksmithgu","description":"Query","repo":"blacksmithgu/obsidian-dataview"}]`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gets.Add(1)
		if r.Header.Get("If-None-Match") == etag {
			hits304.Add(1)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		w.Header().Set("ETag", etag)
		_, _ = io.WriteString(w, payload)
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	first := NewOfficialResolver(OfficialConfig{
		Client:      server.Client(),
		RegistryURL: server.URL + "/community-plugins.json",
		CacheDir:    cacheDir,
	})
	found, err := first.Recognize(context.Background(), "dataview")
	if err != nil || !found {
		t.Fatalf("first Recognize: found=%v err=%v", found, err)
	}
	if gets.Load() != 1 || hits304.Load() != 0 {
		t.Fatalf("expected 1 full GET, got gets=%d hits304=%d", gets.Load(), hits304.Load())
	}

	// Second resolver instance (cold in-memory state, warm on-disk ETag cache).
	second := NewOfficialResolver(OfficialConfig{
		Client:      server.Client(),
		RegistryURL: server.URL + "/community-plugins.json",
		CacheDir:    cacheDir,
	})
	found, err = second.Recognize(context.Background(), "dataview")
	if err != nil || !found {
		t.Fatalf("second Recognize: found=%v err=%v", found, err)
	}
	if gets.Load() != 2 || hits304.Load() != 1 {
		t.Fatalf("expected 1 304 cache hit, got gets=%d hits304=%d", gets.Load(), hits304.Load())
	}
}

func TestOfficialRegistryETagCacheCorruptFallback(t *testing.T) {
	var fullResponses atomic.Int32
	const etag = `"registry-v1"`
	const payload = `[{"id":"dataview","name":"Dataview","author":"blacksmithgu","description":"Query","repo":"blacksmithgu/obsidian-dataview"}]`

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == etag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		fullResponses.Add(1)
		w.Header().Set("ETag", etag)
		_, _ = io.WriteString(w, payload)
	}))
	defer server.Close()

	cacheDir := t.TempDir()
	endpoint := server.URL + "/community-plugins.json"
	cache := newHTTPCache(cacheDir)
	cache.store(endpoint, etag, []byte("{corrupt-json"))

	resolver := NewOfficialResolver(OfficialConfig{
		Client:      server.Client(),
		RegistryURL: endpoint,
		CacheDir:    cacheDir,
	})
	found, err := resolver.Recognize(context.Background(), "dataview")
	if err != nil || !found {
		t.Fatalf("Recognize after corrupt cache: found=%v err=%v", found, err)
	}
	if fullResponses.Load() != 1 {
		t.Fatalf("expected fallback to 1 full GET, got %d", fullResponses.Load())
	}
}

func TestOfficialRegistryETagCacheUnwritableFallback(t *testing.T) {
	const payload = `[{"id":"dataview","name":"Dataview","author":"blacksmithgu","description":"Query","repo":"blacksmithgu/obsidian-dataview"}]`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("ETag", `"v1"`)
		_, _ = io.WriteString(w, payload)
	}))
	defer server.Close()

	// Point CacheDir at a regular file so MkdirAll fails.
	blocker := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	resolver := NewOfficialResolver(OfficialConfig{
		Client:      server.Client(),
		RegistryURL: server.URL + "/community-plugins.json",
		CacheDir:    filepath.Join(blocker, "nested"),
	})
	found, err := resolver.Recognize(context.Background(), "dataview")
	if err != nil || !found {
		t.Fatalf("Recognize with unwritable cache: found=%v err=%v", found, err)
	}
}

func TestObsidianVersionProviderRetriesTransientErrorAndCachesETag(t *testing.T) {
	var attempts atomic.Int32
	const etag = `"desktop-v1"`
	client := roundTripFunc(func(request *http.Request) (*http.Response, error) {
		n := attempts.Add(1)
		if n == 1 {
			return nil, io.ErrUnexpectedEOF
		}
		if request.Header.Get("If-None-Match") == etag {
			return &http.Response{
				StatusCode: http.StatusNotModified,
				Header:     make(http.Header),
				Body:       io.NopCloser(http.NoBody),
				Request:    request,
			}, nil
		}
		header := make(http.Header)
		header.Set("ETag", etag)
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     header,
			Body:       io.NopCloser(io.NopCloser(stringReader(`{"latestVersion":"1.8.10"}`))),
			Request:    request,
		}, nil
	})
	provider := NewObsidianVersionProvider(client, "https://example.test/desktop-releases.json")
	provider.cache = newHTTPCache(t.TempDir())

	version, err := provider.Latest(context.Background())
	if err != nil || version != "1.8.10" {
		t.Fatalf("first Latest: version=%q err=%v", version, err)
	}
	if attempts.Load() != 2 {
		t.Fatalf("expected 1 retry after EOF (2 attempts), got %d", attempts.Load())
	}

	version, err = provider.Latest(context.Background())
	if err != nil || version != "1.8.10" {
		t.Fatalf("cached Latest: version=%q err=%v", version, err)
	}
	if attempts.Load() != 3 {
		t.Fatalf("expected 3rd attempt (304 hit), got %d", attempts.Load())
	}
}

type stringReader string

func (s stringReader) Read(p []byte) (int, error) {
	return copy(p, s), io.EOF
}
