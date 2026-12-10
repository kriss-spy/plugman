package source

import (
	"context"
	"fmt"
)

const DefaultDesktopReleasesURL = "https://raw.githubusercontent.com/obsidianmd/obsidian-releases/HEAD/desktop-releases.json"

// ObsidianVersionProvider resolves the current stable desktop release without
// starting Obsidian or executing installed plugin code.
type ObsidianVersionProvider struct {
	client HTTPDoer
	url    string
	cache  *httpCache
}

func NewObsidianVersionProvider(client HTTPDoer, endpoint string) *ObsidianVersionProvider {
	var cache *httpCache
	if client == nil {
		client = defaultHTTPClient(DefaultGitHubAPIBaseURL)
		cache = defaultHTTPCache()
	}
	if endpoint == "" {
		endpoint = DefaultDesktopReleasesURL
	}
	return &ObsidianVersionProvider{client: client, url: endpoint, cache: cache}
}

func (p *ObsidianVersionProvider) Latest(ctx context.Context) (string, error) {
	var metadata struct {
		LatestVersion string `json:"latestVersion"`
	}
	if err := fetchCachedJSON(ctx, p.client, p.cache, "read Obsidian compatibility target", p.url, targetMetadataLimit, &metadata); err != nil {
		return "", fmt.Errorf("read Obsidian compatibility target: %w", err)
	}
	if metadata.LatestVersion == "" {
		return "", fmt.Errorf("read Obsidian compatibility target: malformed metadata")
	}
	if _, err := parseSemver(metadata.LatestVersion); err != nil {
		return "", fmt.Errorf("read Obsidian compatibility target: invalid latestVersion: %w", err)
	}
	return metadata.LatestVersion, nil
}
