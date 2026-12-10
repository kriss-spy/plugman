package source

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

func TestGitHubResolverResolvesExactPrerelease(t *testing.T) {
	t.Parallel()

	doer := &recordingDoer{responses: map[string]fakeResponse{
		"https://api.test/repos/old/plugin":                                          {body: `{"full_name":"new/plugin"}`},
		"https://api.test/repos/new/plugin/releases/tags/2.0.0-beta.1":               {body: `{"tag_name":"2.0.0-beta.1","html_url":"https://github.com/new/plugin/releases/tag/2.0.0-beta.1","prerelease":true,"assets":[{"name":"manifest.json","browser_download_url":"https://github.com/new/plugin/releases/download/2.0.0-beta.1/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/new/plugin/releases/download/2.0.0-beta.1/main.js"}]}`},
		"https://github.com/new/plugin/releases/download/2.0.0-beta.1/manifest.json": {body: `{"id":"plugin-id","name":"Plugin","version":"2.0.0-beta.1","minAppVersion":"1.5.0"}`},
	}}

	release, provenance, err := newGitHubTestResolver(doer).Resolve(context.Background(), "https://github.com/old/plugin/releases/tag/2.0.0-beta.1", Target{ObsidianVersion: "1.8.0"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if release.PluginID != "plugin-id" || release.Version != "2.0.0-beta.1" || release.Repository != "new/plugin" {
		t.Fatalf("release identity = %#v", release)
	}
	if provenance.Repository != "https://github.com/new/plugin" || provenance.Release != "2.0.0-beta.1" {
		t.Fatalf("provenance = %#v", provenance)
	}
	assertNeverDownloadedPluginCode(t, doer.requests)
}

func TestGitHubResolverSelectsNewestCompatibleStableRelease(t *testing.T) {
	t.Parallel()

	doer := &recordingDoer{responses: map[string]fakeResponse{
		"https://api.test/repos/acme/plugin": {body: `{"full_name":"acme-renamed/plugin"}`},
		"https://api.test/repos/acme-renamed/plugin/releases?per_page=100&page=1": {body: `[
			{"tag_name":"2.1.0-beta.1","html_url":"https://github.com/acme-renamed/plugin/releases/tag/2.1.0-beta.1","prerelease":true,"assets":[]},
			{"tag_name":"2.0.0","html_url":"https://github.com/acme-renamed/plugin/releases/tag/2.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme-renamed/plugin/releases/download/2.0.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme-renamed/plugin/releases/download/2.0.0/main.js"}]},
			{"tag_name":"1.10.0","html_url":"https://github.com/acme-renamed/plugin/releases/tag/1.10.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme-renamed/plugin/releases/download/1.10.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme-renamed/plugin/releases/download/1.10.0/main.js"},{"name":"styles.css","browser_download_url":"https://github.com/acme-renamed/plugin/releases/download/1.10.0/styles.css"}]},
			{"tag_name":"1.9.0","html_url":"https://github.com/acme-renamed/plugin/releases/tag/1.9.0","draft":true,"assets":[]}
		]`},
		"https://github.com/acme-renamed/plugin/releases/download/2.0.0/manifest.json":  {body: `{"id":"plugin-id","name":"Plugin","version":"2.0.0","minAppVersion":"2.0.0"}`},
		"https://github.com/acme-renamed/plugin/releases/download/1.10.0/manifest.json": {body: `{"id":"plugin-id","name":"Plugin","version":"1.10.0","minAppVersion":"1.7.0"}`},
	}}

	release, provenance, err := newGitHubTestResolver(doer).Resolve(context.Background(), "https://github.com/acme/plugin", Target{ObsidianVersion: "1.8.0"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if release.Version != "1.10.0" || release.MinimumObsidianVersion != "1.7.0" || release.Assets.Styles == nil {
		t.Fatalf("selected release = %#v", release)
	}
	if provenance.Repository != "https://github.com/acme-renamed/plugin" || provenance.Release != "1.10.0" {
		t.Fatalf("provenance = %#v", provenance)
	}
	assertNeverDownloadedPluginCode(t, doer.requests)
}

func TestGitHubResolverAcceptsManifestWithoutMinAppVersion(t *testing.T) {
	t.Parallel()

	doer := &recordingDoer{responses: map[string]fakeResponse{
		"https://api.test/repos/acme/plugin":                                   {body: `{"full_name":"acme/plugin"}`},
		"https://api.test/repos/acme/plugin/releases/tags/1.0.0":               {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/main.js"}]}`},
		"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json": {body: `{"id":"plugin","name":"Plugin","version":"1.0.0"}`},
	}}

	release, _, err := newGitHubTestResolver(doer).Resolve(context.Background(), "https://github.com/acme/plugin/releases/tag/1.0.0", Target{ObsidianVersion: "1.8.0"})
	if err != nil {
		t.Fatalf("Resolve() error = %v", err)
	}
	if release.PluginID != "plugin" || release.Version != "1.0.0" || release.MinimumObsidianVersion != "" {
		t.Fatalf("release = %#v", release)
	}
}

func TestGitHubResolverRejectsNamelessManifest(t *testing.T) {
	for _, manifest := range []string{
		`{"id":"plugin","version":"1.0.0"}`,
		`{"id":"plugin","name":"","version":"1.0.0"}`,
	} {
		doer := &recordingDoer{responses: map[string]fakeResponse{
			"https://api.test/repos/acme/plugin":                                   {body: `{"full_name":"acme/plugin"}`},
			"https://api.test/repos/acme/plugin/releases/tags/1.0.0":               {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/main.js"}]}`},
			"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json": {body: manifest},
		}}
		_, _, err := newGitHubTestResolver(doer).Resolve(context.Background(), "https://github.com/acme/plugin/releases/tag/1.0.0", Target{ObsidianVersion: "1.15.1"})
		assertSourceError(t, err, ErrorMalformedMetadata, 0)
		if !strings.Contains(err.Error(), "name") {
			t.Fatalf("expected missing name diagnostic, got %v", err)
		}
		assertNeverDownloadedPluginCode(t, doer.requests)
	}
}

func TestReleaseAssetsExcludeBundledSettings(t *testing.T) {
	assets, err := requiredAssets([]githubAsset{
		{Name: "manifest.json", URL: "manifest"},
		{Name: "main.js", URL: "main"},
		{Name: "data.json", URL: "settings"},
		{Name: "data.json.bak", URL: "saved-settings"},
	})
	if err != nil || assets.Manifest.URL != "manifest" || assets.MainJS.URL != "main" || assets.Styles != nil {
		t.Fatalf("release assets=%+v error=%v", assets, err)
	}
}

func TestGitHubResolverRejectsMalformedInputsAndReleases(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		input    string
		response map[string]fakeResponse
		wantCode ErrorCode
	}{
		{name: "non HTTPS URL", input: "http://github.com/acme/plugin", wantCode: ErrorInvalidGitHubURL},
		{name: "unsupported tree URL", input: "https://github.com/acme/plugin/tree/main", wantCode: ErrorInvalidGitHubURL},
		{
			name:  "missing main asset",
			input: "https://github.com/acme/plugin/releases/tag/1.0.0",
			response: map[string]fakeResponse{
				"https://api.test/repos/acme/plugin":                     {body: `{"full_name":"acme/plugin"}`},
				"https://api.test/repos/acme/plugin/releases/tags/1.0.0": {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"}]}`},
			},
			wantCode: ErrorMalformedMetadata,
		},
		{
			name:  "tag and manifest differ",
			input: "https://github.com/acme/plugin/releases/tag/1.0.0",
			response: map[string]fakeResponse{
				"https://api.test/repos/acme/plugin":                                   {body: `{"full_name":"acme/plugin"}`},
				"https://api.test/repos/acme/plugin/releases/tags/1.0.0":               {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/main.js"}]}`},
				"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json": {body: `{"id":"plugin-id","name":"Plugin","version":"1.0.1","minAppVersion":"1.0.0"}`},
			},
			wantCode: ErrorMalformedMetadata,
		},
		{
			name:  "incompatible exact release",
			input: "https://github.com/acme/plugin/releases/tag/1.0.0",
			response: map[string]fakeResponse{
				"https://api.test/repos/acme/plugin":                                   {body: `{"full_name":"acme/plugin"}`},
				"https://api.test/repos/acme/plugin/releases/tags/1.0.0":               {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/main.js"}]}`},
				"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json": {body: `{"id":"plugin-id","name":"Plugin","version":"1.0.0","minAppVersion":"2.0.0"}`},
			},
			wantCode: ErrorNoCompatibleRelease,
		},
		{
			name:  "arbitrary HTTPS asset host",
			input: "https://github.com/acme/plugin/releases/tag/1.0.0",
			response: map[string]fakeResponse{
				"https://api.test/repos/acme/plugin":                     {body: `{"full_name":"acme/plugin"}`},
				"https://api.test/repos/acme/plugin/releases/tags/1.0.0": {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://evil.example/manifest.json"},{"name":"main.js","browser_download_url":"https://evil.example/main.js"}]}`},
			},
			wantCode: ErrorMalformedMetadata,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			doer := &recordingDoer{responses: tt.response}
			_, _, err := newGitHubTestResolver(doer).Resolve(context.Background(), tt.input, Target{ObsidianVersion: "1.8.0"})
			var sourceErr *Error
			if !errors.As(err, &sourceErr) || sourceErr.Code != tt.wantCode {
				t.Fatalf("Resolve() error = %T %v, want code %q", err, err, tt.wantCode)
			}
			assertNeverDownloadedPluginCode(t, doer.requests)
		})
	}
}

func TestGitHubReleaseAssetURLTrustBoundary(t *testing.T) {
	t.Parallel()

	if err := ValidateReleaseAssetURL("https://github.com/acme/plugin/releases/download/1.2.3/main.js", "acme/plugin", "1.2.3", "main.js"); err != nil {
		t.Fatalf("documented browser_download_url rejected: %v", err)
	}
	for _, value := range []string{
		"https://evil.example/acme/plugin/releases/download/1.2.3/main.js",
		"https://github.com/other/plugin/releases/download/1.2.3/main.js",
		"https://github.com/acme/plugin/releases/download/9.9.9/main.js",
		"https://github.com/acme/plugin/releases/download/1.2.3/manifest.json",
	} {
		if err := ValidateReleaseAssetURL(value, "acme/plugin", "1.2.3", "main.js"); err == nil {
			t.Fatalf("untrusted metadata URL accepted: %s", value)
		}
	}

	for _, value := range []string{
		"https://release-assets.githubusercontent.com/github-production-release-asset/file?sp=r",
		"https://objects.githubusercontent.com/github-production-release-asset/file?sig=x",
		"https://objects-origin.githubusercontent.com/github-production-release-asset/file?sig=x",
		"https://github-releases.githubusercontent.com/file?sig=x",
	} {
		if err := ValidateReleaseAssetRedirectURL(value); err != nil {
			t.Fatalf("documented GitHub release redirect rejected for %s: %v", value, err)
		}
	}
	if err := ValidateReleaseAssetRedirectURL("https://evil.example/github-production-release-asset/file"); err == nil {
		t.Fatal("arbitrary HTTPS redirect host accepted")
	}
}

func TestGitHubResolverRestrictsReleaseManifestRedirect(t *testing.T) {
	t.Parallel()

	for _, test := range []struct {
		name      string
		finalURL  string
		wantError bool
	}{
		{name: "GitHub release CDN", finalURL: "https://release-assets.githubusercontent.com/github-production-release-asset/file?sig=x"},
		{name: "arbitrary HTTPS host", finalURL: "https://evil.example/manifest.json", wantError: true},
	} {
		test := test
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			manifestURL := "https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"
			doer := &recordingDoer{responses: map[string]fakeResponse{
				"https://api.test/repos/acme/plugin":                     {body: `{"full_name":"acme/plugin"}`},
				"https://api.test/repos/acme/plugin/releases/tags/1.0.0": {body: `{"tag_name":"1.0.0","html_url":"https://github.com/acme/plugin/releases/tag/1.0.0","assets":[{"name":"manifest.json","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/manifest.json"},{"name":"main.js","browser_download_url":"https://github.com/acme/plugin/releases/download/1.0.0/main.js"}]}`},
				manifestURL: {body: `{"id":"plugin","name":"Plugin","version":"1.0.0","minAppVersion":"1.0.0"}`, finalURL: test.finalURL},
			}}
			_, _, err := newGitHubTestResolver(doer).Resolve(context.Background(), "https://github.com/acme/plugin/releases/tag/1.0.0", Target{ObsidianVersion: "1.8.0"})
			if test.wantError {
				assertSourceError(t, err, ErrorMalformedMetadata, 0)
			} else if err != nil {
				t.Fatalf("Resolve() error = %v", err)
			}
		})
	}
}

func newGitHubTestResolver(client HTTPDoer) *GitHubResolver {
	return NewGitHubResolver(GitHubConfig{Client: client, APIBaseURL: "https://api.test"})
}

func assertNeverDownloadedPluginCode(t *testing.T, requests []string) {
	t.Helper()
	for _, endpoint := range requests {
		if strings.HasSuffix(endpoint, "/main.js") || strings.HasSuffix(endpoint, "/styles.css") {
			t.Fatalf("resolver downloaded plugin code from %q", endpoint)
		}
	}
}

type fakeResponse struct {
	status   int
	body     string
	header   http.Header
	finalURL string
}

type recordingDoer struct {
	responses map[string]fakeResponse
	requests  []string
}

func (d *recordingDoer) Do(request *http.Request) (*http.Response, error) {
	d.requests = append(d.requests, request.URL.String())
	response, ok := d.responses[request.URL.String()]
	if !ok {
		return nil, errors.New("unexpected request: " + request.URL.String())
	}
	status := response.status
	if status == 0 {
		status = http.StatusOK
	}
	finalRequest := request
	if response.finalURL != "" {
		var err error
		finalRequest, err = http.NewRequestWithContext(request.Context(), request.Method, response.finalURL, nil)
		if err != nil {
			return nil, err
		}
	}
	return &http.Response{
		StatusCode: status,
		Header:     response.header,
		Body:       io.NopCloser(strings.NewReader(response.body)),
		Request:    finalRequest,
	}, nil
}

func TestReleaseAssetsRetainGitHubDigests(t *testing.T) {
	var release githubRelease
	if err := json.Unmarshal([]byte(`{"assets":[
		{"name":"manifest.json","browser_download_url":"manifest","digest":"sha256:manifest"},
		{"name":"main.js","browser_download_url":"main","digest":"sha256:main"},
		{"name":"styles.css","browser_download_url":"styles","digest":"sha256:styles"}
	]}`), &release); err != nil {
		t.Fatal(err)
	}
	assets, err := requiredAssets(release.Assets)
	if err != nil {
		t.Fatal(err)
	}
	if assets.Manifest.Digest != "sha256:manifest" || assets.MainJS.Digest != "sha256:main" || assets.Styles == nil || assets.Styles.Digest != "sha256:styles" {
		t.Fatalf("release digests were lost: %+v", assets)
	}
}

func TestGitHubResolveNewestSortsDescendingBeforeFetchingManifests(t *testing.T) {
	doer := &recordingDoer{
		responses: map[string]fakeResponse{
			"https://api.github.com/repos/owner/repo": {
				body: `{"full_name":"owner/repo"}`,
			},
			// Releases returned in ascending order (1.0.0, 1.5.0, 2.0.0).
			"https://api.github.com/repos/owner/repo/releases?per_page=100&page=1": {
				body: `[
					{"tag_name":"1.0.0","html_url":"https://github.com/owner/repo/releases/tag/1.0.0","assets":[
						{"name":"manifest.json","browser_download_url":"https://github.com/owner/repo/releases/download/1.0.0/manifest.json"},
						{"name":"main.js","browser_download_url":"https://github.com/owner/repo/releases/download/1.0.0/main.js"}
					]},
					{"tag_name":"1.5.0","html_url":"https://github.com/owner/repo/releases/tag/1.5.0","assets":[
						{"name":"manifest.json","browser_download_url":"https://github.com/owner/repo/releases/download/1.5.0/manifest.json"},
						{"name":"main.js","browser_download_url":"https://github.com/owner/repo/releases/download/1.5.0/main.js"}
					]},
					{"tag_name":"2.0.0","html_url":"https://github.com/owner/repo/releases/tag/2.0.0","assets":[
						{"name":"manifest.json","browser_download_url":"https://github.com/owner/repo/releases/download/2.0.0/manifest.json"},
						{"name":"main.js","browser_download_url":"https://github.com/owner/repo/releases/download/2.0.0/main.js"}
					]}
				]`,
			},
			// Only 2.0.0/manifest.json should be fetched; 1.0.0 and 1.5.0 are intentionally absent.
			"https://github.com/owner/repo/releases/download/2.0.0/manifest.json": {
				body: `{"id":"demo","name":"Demo","version":"2.0.0","minAppVersion":"1.5.0"}`,
			},
		},
	}
	resolver := NewGitHubResolver(GitHubConfig{Client: doer})
	release, _, err := resolver.Resolve(context.Background(), "https://github.com/owner/repo", Target{ObsidianVersion: "1.8.0"})
	if err != nil {
		t.Fatalf("Resolve: %v", err)
	}
	if release.Version != "2.0.0" {
		t.Fatalf("expected 2.0.0, got %s", release.Version)
	}
	manifestFetches := 0
	for _, req := range doer.requests {
		if strings.HasSuffix(req, "/manifest.json") {
			manifestFetches++
		}
	}
	if manifestFetches != 1 {
		t.Fatalf("expected exactly 1 manifest fetch, got %d: %v", manifestFetches, doer.requests)
	}
}
