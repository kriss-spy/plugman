package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kriss-spy/plugman/internal/manager"
	"github.com/kriss-spy/plugman/internal/obsidian"
	"github.com/kriss-spy/plugman/internal/source"
	"github.com/kriss-spy/plugman/internal/stage"
)

func TestMain(m *testing.M) {
	configHook = func(config manager.Config) manager.Config {
		config.LiveClient = &cliTestLiveClient{probeErr: obsidian.ErrObsidianNotRunning}
		return config
	}
	os.Exit(m.Run())
}

type cliTestLiveClient struct{ probeErr error }

func (f *cliTestLiveClient) Probe(context.Context) error { return f.probeErr }

func (f *cliTestLiveClient) Inspect(context.Context, string) (obsidian.PluginState, error) {
	return obsidian.PluginState{}, nil
}

func (*cliTestLiveClient) Disable(context.Context, string) error { return nil }
func (*cliTestLiveClient) Unload(context.Context, string) error  { return nil }
func (*cliTestLiveClient) Refresh(context.Context) error         { return nil }
func (*cliTestLiveClient) Reload(context.Context, string) error  { return nil }
func (*cliTestLiveClient) Enable(context.Context, string) error  { return nil }

func TestListJSONUsesManagerReportSchema(t *testing.T) {
	vaultRoot := t.TempDir()
	pluginRoot := filepath.Join(vaultRoot, ".obsidian", "plugins", "dataview")
	if err := os.MkdirAll(pluginRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pluginRoot, "manifest.json"), []byte(`{"id":"dataview","version":"0.5.67"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"list", "--json"}, vaultRoot, &stdout, &stderr)

	if exitCode != 0 {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
	if strings.Contains(stdout.String(), "\x1b") {
		t.Errorf("JSON contains ANSI escape: %q", stdout.String())
	}
	var output struct {
		SchemaVersion int `json:"schemaVersion"`
		Plugins       []struct {
			ID string `json:"id"`
		} `json:"plugins"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &output); err != nil {
		t.Fatalf("decode JSON: %v\n%s", err, stdout.String())
	}
	if output.SchemaVersion != 1 || len(output.Plugins) != 1 || output.Plugins[0].ID != "dataview" {
		t.Errorf("output = %#v", output)
	}
}

func TestBareUpdateAcceptsUpdateAllMode(t *testing.T) {
	vaultRoot := emptyVault(t)
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"update", "--dry-run"}, vaultRoot, &stdout, &stderr)

	if exitCode != 0 || !strings.Contains(stdout.String(), "PLUGIN") {
		t.Fatalf("exit code = %d, stderr = %q", exitCode, stderr.String())
	}
}

func TestOutdatedJSONOnEmptyVault(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"outdated", "--json"}, emptyVault(t), &stdout, &stderr)
	if exitCode != 0 || !strings.Contains(stdout.String(), `"schemaVersion":1`) {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
}

func TestOutdatedInteractiveShowsNetworkProgress(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exitCode := runCommand([]string{"outdated"}, emptyVault(t), strings.NewReader(""), &stdout, &stderr, true)
	if exitCode != 0 || !strings.Contains(stderr.String(), "Checking plugin releases") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
}

func TestUninstallNonInteractiveRequiresYes(t *testing.T) {
	vault := cliVaultWithPlugin(t, "demo", true)
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"uninstall", "demo"}, vault, &stdout, &stderr)
	if exitCode != 1 || !strings.Contains(stderr.String(), "requires --yes") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(vault, ".obsidian", "plugins", "demo")); err != nil {
		t.Fatalf("unconfirmed uninstall changed Vault: %v", err)
	}
}

func TestUninstallPromptsOnceAndCanCancel(t *testing.T) {
	vault := cliVaultWithPlugin(t, "demo", true)
	var stdout, stderr bytes.Buffer
	exitCode := runCommand([]string{"uninstall", "demo"}, vault, strings.NewReader("n\n"), &stdout, &stderr, true)
	if exitCode != 0 || strings.Count(stdout.String(), "Uninstall these plugins?") != 1 || !strings.Contains(stdout.String(), "demo") || !strings.Contains(stdout.String(), "Cancelled") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
}

func TestUninstallYesRemovesPluginFolder(t *testing.T) {
	vault := cliVaultWithPlugin(t, "demo", false)
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"uninstall", "--yes", "demo"}, vault, &stdout, &stderr)
	if exitCode != 0 {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(vault, ".obsidian", "plugins", "demo")); !os.IsNotExist(err) {
		t.Fatalf("plugin folder remains: %v", err)
	}
}

func TestUninstallDryRunDoesNotRequireConfirmationOrChangeVault(t *testing.T) {
	vault := cliVaultWithPlugin(t, "demo", false)
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"uninstall", "--dry-run", "demo"}, vault, &stdout, &stderr)
	if exitCode != 0 || !strings.Contains(stdout.String(), "uninstall") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(vault, ".obsidian", "plugins", "demo")); err != nil {
		t.Fatalf("dry-run changed Vault: %v", err)
	}
}

func TestExportWritesPluginListPath(t *testing.T) {
	vault := emptyVault(t)
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"export", "saved.plugins"}, vault, &stdout, &stderr)
	if exitCode != 0 || !strings.Contains(stdout.String(), "Exported 0 plugins") {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
	if _, err := os.Stat(filepath.Join(vault, "saved.plugins")); err != nil {
		t.Fatalf("export missing: %v", err)
	}
}

func TestHelpListsUpdateCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if exitCode := run(nil, t.TempDir(), &stdout, &stderr); exitCode != 0 {
		t.Fatalf("exit code = %d", exitCode)
	}
	if !strings.Contains(stdout.String(), "update") {
		t.Fatalf("help = %q", stdout.String())
	}
}

func TestHelpFlagPrintsHelpAndSucceeds(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"--help"}, t.TempDir(), &stdout, &stderr)
	if exitCode != 0 || !strings.Contains(stdout.String(), "Usage: plugman") || stderr.Len() != 0 {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
}

func TestShortHelpFlagPrintsHelpAndSucceeds(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"-h"}, t.TempDir(), &stdout, &stderr)
	if exitCode != 0 || !strings.Contains(stdout.String(), "Usage: plugman") || stderr.Len() != 0 {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
}

func TestHelpCommandPrintsHelpAndSucceeds(t *testing.T) {
	var stdout, stderr bytes.Buffer
	exitCode := run([]string{"help"}, t.TempDir(), &stdout, &stderr)
	if exitCode != 0 || !strings.Contains(stdout.String(), "Usage: plugman") || stderr.Len() != 0 {
		t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
	}
}

func TestResolvedVersionSupportsReleaseBuildsAndGoInstall(t *testing.T) {
	tests := []struct {
		name, linked, module, want string
	}{
		{name: "release build", linked: "v1.2.3", module: "v9.9.9", want: "v1.2.3"},
		{name: "go install", linked: "dev", module: "v1.2.3", want: "v1.2.3"},
		{name: "local build", linked: "dev", module: "(devel)", want: "dev"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if got := resolvedVersion(test.linked, test.module); got != test.want {
				t.Fatalf("resolvedVersion(%q, %q) = %q, want %q", test.linked, test.module, got, test.want)
			}
		})
	}
}

func TestSubcommandHelpPrintsUsageAndSucceeds(t *testing.T) {
	commands := []string{"install", "update", "uninstall", "list", "outdated", "info", "export"}
	for _, command := range commands {
		t.Run(command, func(t *testing.T) {
			var stdout, stderr bytes.Buffer
			exitCode := run([]string{command, "--help"}, t.TempDir(), &stdout, &stderr)
			if exitCode != 0 || !strings.Contains(stderr.String(), "Usage of "+command) {
				t.Fatalf("exit = %d, stdout = %q, stderr = %q", exitCode, stdout.String(), stderr.String())
			}
		})
	}
}

func emptyVault(t *testing.T) string {
	t.Helper()
	vault := t.TempDir()
	if err := os.MkdirAll(filepath.Join(vault, ".obsidian"), 0o755); err != nil {
		t.Fatal(err)
	}
	return vault
}

func cliVaultWithPlugin(t *testing.T, id string, enabled bool) string {
	t.Helper()
	vault := emptyVault(t)
	plugin := filepath.Join(vault, ".obsidian", "plugins", id)
	if err := os.MkdirAll(plugin, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugin, "manifest.json"), []byte(`{"id":"`+id+`","version":"1.0.0"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	enabledJSON := "[]"
	if enabled {
		enabledJSON = `["` + id + `"]`
	}
	if err := os.WriteFile(filepath.Join(vault, ".obsidian", "community-plugins.json"), []byte(enabledJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	return vault
}

func TestChecksumPolicyFlagsAndWarnings(t *testing.T) {
	previousHook := configHook
	defer func() { configHook = previousHook }()
	configHook = func(config manager.Config) manager.Config {
		config = previousHook(config)
		config.TargetVersion = checksumTarget{}
		config.Official = checksumResolver{}
		config.Stager = stage.New(stage.Config{Client: checksumAssets{}})
		return config
	}
	for _, command := range []string{"install", "update"} {
		for _, strict := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/strict=%t", command, strict), func(t *testing.T) {
				vault := emptyVault(t)
				if command == "update" {
					plugin := filepath.Join(vault, ".obsidian", "plugins", "demo")
					if err := os.MkdirAll(plugin, 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(filepath.Join(plugin, "manifest.json"), []byte(`{"id":"demo","version":"0.9.0"}`), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				args := []string{command, "--dry-run"}
				if strict {
					args = append(args, "--require-checksums")
				}
				args = append(args, "demo")
				var stdout, stderr bytes.Buffer
				code := run(args, vault, &stdout, &stderr)
				if strict {
					if code != 1 || !strings.Contains(stderr.String(), "no published SHA-256 checksum") || stdout.Len() != 0 {
						t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
					}
				} else if code != 0 || !strings.Contains(stderr.String(), "warning:") || !strings.Contains(stderr.String(), "cannot be verified") || !strings.Contains(stdout.String(), "demo") {
					t.Fatalf("exit=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
				}
				if strings.Contains(stdout.String(), "warning:") {
					t.Fatal("warning leaked into stdout")
				}
			})
		}
	}
}

type checksumTarget struct{}

func (checksumTarget) Latest(context.Context) (string, error) { return "1.8.0", nil }

type checksumResolver struct{}

func (checksumResolver) Lookup(context.Context, string) (source.OfficialPlugin, error) {
	return source.OfficialPlugin{ID: "demo", Repository: "owner/demo"}, nil
}
func (checksumResolver) ResolveExact(ctx context.Context, _ source.OfficialPlugin, _ string, target source.Target) (source.Release, error) {
	return checksumResolver{}.Resolve(ctx, "demo", target)
}
func (checksumResolver) Resolve(context.Context, string, source.Target) (source.Release, error) {
	base := "https://github.com/owner/demo/releases/download/1.0.0/"
	return source.Release{PluginID: "demo", Repository: "owner/demo", Version: "1.0.0", MinimumObsidianVersion: "1.0.0",
		Assets: source.ReleaseAssets{Manifest: source.AssetRef{Name: "manifest.json", URL: base + "manifest.json"}, MainJS: source.AssetRef{Name: "main.js", URL: base + "main.js"}},
	}, nil
}

type checksumAssets struct{}

func (checksumAssets) Do(request *http.Request) (*http.Response, error) {
	body := "plugin code"
	if strings.HasSuffix(request.URL.Path, "manifest.json") {
		body = `{"id":"demo","name":"Demo","version":"1.0.0","minAppVersion":"1.0.0"}`
	}
	return &http.Response{StatusCode: http.StatusOK, Request: request, Body: io.NopCloser(strings.NewReader(body)), ContentLength: int64(len(body))}, nil
}
