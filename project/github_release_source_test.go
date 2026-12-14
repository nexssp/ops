package project

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func githubReleaseTestManifest() Manifest {
	manifest := deploymentTestManifest()
	manifest.OPS.Setup.Settings = append(manifest.OPS.Setup.Settings, Setting{
		ID: "GH_RELEASE_TOKEN", Label: "GitHub Release access", Type: SettingString, Required: true, Secret: true,
	})
	manifest.OPS.Deployment.Artifact = ArtifactSpec{
		Path:            "dist/ops-artifact",
		ExecutableFiles: []string{"bin/invoicerx"},
		GitHubRelease: &GitHubReleaseSourceSpec{
			Repository:          "owner/repository",
			TokenSetting:        "GH_RELEASE_TOKEN",
			ArchiveAssetPattern: "invoicerx-{commit}.tar.gz",
		},
	}
	return manifest
}

func TestValidateGitHubReleaseSourceRequiresNativeSecretAndRejectsEnvironmentBindings(t *testing.T) {
	manifest := githubReleaseTestManifest()
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate(valid GitHub source) error = %v", err)
	}

	manifest.OPS.Deployment.Environment = append(manifest.OPS.Deployment.Environment, EnvironmentBinding{
		Name: "GH_RELEASE_TOKEN", Setting: "GH_RELEASE_TOKEN",
	})
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "runtime environment") {
		t.Fatalf("Validate(runtime token binding) error = %v, want runtime binding rejection", err)
	}

	manifest = githubReleaseTestManifest()
	manifest.OPS.Deployment.BuildEnvironment = []BuildEnvironmentBinding{{Name: "GH_RELEASE_TOKEN", Setting: "GH_RELEASE_TOKEN"}}
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "build environment") {
		t.Fatalf("Validate(build token binding) error = %v, want build binding rejection", err)
	}

	manifest = githubReleaseTestManifest()
	manifest.OPS.Setup.Settings[len(manifest.OPS.Setup.Settings)-1].Secret = false
	if err := Validate(manifest); err == nil || !strings.Contains(err.Error(), "secret setup setting") {
		t.Fatalf("Validate(non-secret source setting) error = %v, want native secret requirement", err)
	}

	manifest = githubReleaseTestManifest()
	manifest.OPS.Deployment.EnvironmentFromSettings = true
	if err := Validate(manifest); err != nil {
		t.Fatalf("Validate(bulk runtime inference) error = %v, want setup-only token omitted", err)
	}
	normalized, err := normalizeManifest(manifest)
	if err != nil {
		t.Fatalf("normalizeManifest(bulk runtime inference) error = %v", err)
	}
	for _, binding := range normalized.OPS.Deployment.Environment {
		if binding.Setting == "GH_RELEASE_TOKEN" {
			t.Fatal("GitHub Release access token was inferred into the runtime environment")
		}
	}
}

func TestSummarizeGitHubReleasesRejectsDuplicateAssetPairs(t *testing.T) {
	commit := strings.Repeat("a", 40)
	archiveName := "invoicerx-" + commit + ".tar.gz"
	source := GitHubReleaseSourceSpec{Repository: "owner/repository", ArchiveAssetPattern: "invoicerx-{commit}.tar.gz"}
	releases := []githubReleaseResponse{
		{
			TagName: "v1.0.0",
			Assets: []githubReleaseAsset{
				{Name: archiveName, Size: 100},
				{Name: archiveName + ".sha256", Size: 80},
				{Name: archiveName + ".sha256", Size: 80},
			},
		},
	}
	results, err := summarizeGitHubReleases(releases, source)
	if err != nil {
		t.Fatalf("summarizeGitHubReleases() error = %v", err)
	}
	if len(results) != 1 || results[0].Fetchable {
		t.Fatalf("duplicate asset pair was marked fetchable: %+v", results)
	}
}

func TestGitHubReleaseAPIRejectsDuplicateTagsBeforeDownload(t *testing.T) {
	commit := strings.Repeat("b", 40)
	archiveName := "invoicerx-" + commit + ".tar.gz"
	release := githubReleaseResponse{
		TagName: "v2.0.0",
		Assets: []githubReleaseAsset{
			{ID: json.Number("101"), Name: archiveName, Size: 100},
			{ID: json.Number("102"), Name: archiveName + ".sha256", Size: 80},
		},
	}
	var assetRequests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if strings.Contains(request.URL.Path, "/releases/assets/") {
			assetRequests++
			writer.WriteHeader(http.StatusNotFound)
			return
		}
		writer.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(writer).Encode([]githubReleaseResponse{release, release})
	}))
	defer server.Close()
	apiURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	project := testProjectContext(t, githubReleaseTestManifest())
	api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
	_, _, _, err = api.Fetch(context.Background(), *project.Manifest.OPS.Deployment.Artifact.GitHubRelease, "", "v2.0.0", project)
	if err == nil || !strings.Contains(err.Error(), "not available") {
		t.Fatalf("Fetch(duplicate tag) error = %v, want duplicate-tag rejection", err)
	}
	if assetRequests != 0 {
		t.Fatalf("asset requests = %d, want no download for duplicate tags", assetRequests)
	}
}

func TestResolveGitHubTagCommitSupportsLightweightAndAnnotatedTags(t *testing.T) {
	commit := strings.Repeat("a", 40)
	tagObject := strings.Repeat("b", 40)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/owner/repository/git/ref/tags/lightweight":
			_ = json.NewEncoder(writer).Encode(githubGitReference{Ref: "refs/tags/lightweight", Object: githubGitObject{Type: "commit", SHA: commit}})
		case "/repos/owner/repository/git/ref/tags/annotated":
			_ = json.NewEncoder(writer).Encode(githubGitReference{Ref: "refs/tags/annotated", Object: githubGitObject{Type: "tag", SHA: tagObject}})
		case "/repos/owner/repository/git/tags/" + tagObject:
			_ = json.NewEncoder(writer).Encode(githubAnnotatedTag{Object: githubGitObject{Type: "commit", SHA: commit}})
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	apiURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
	source := GitHubReleaseSourceSpec{Repository: "owner/repository", ArchiveAssetPattern: "invoicerx-{commit}.tar.gz"}
	for _, tag := range []string{"lightweight", "annotated"} {
		resolved, err := api.resolveTagCommit(context.Background(), source, "", tag)
		if err != nil || resolved != commit {
			t.Fatalf("resolveTagCommit(%q) = %q, %v; want %q", tag, resolved, err, commit)
		}
	}
}

func TestGitHubReleaseFetchRejectsTagCommitMismatchBeforeDownload(t *testing.T) {
	assetCommit := strings.Repeat("c", 40)
	tagCommit := strings.Repeat("d", 40)
	archiveName := "invoicerx-" + assetCommit + ".tar.gz"
	release := githubReleaseResponse{TagName: "v2.1.0", Assets: []githubReleaseAsset{
		{ID: json.Number("101"), Name: archiveName, Size: 100},
		{ID: json.Number("102"), Name: archiveName + ".sha256", Size: 80},
	}}
	var assetRequests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/owner/repository/releases":
			_ = json.NewEncoder(writer).Encode([]githubReleaseResponse{release})
		case "/repos/owner/repository/git/ref/tags/v2.1.0":
			_ = json.NewEncoder(writer).Encode(githubGitReference{Ref: "refs/tags/v2.1.0", Object: githubGitObject{Type: "commit", SHA: tagCommit}})
		default:
			if strings.Contains(request.URL.Path, "/releases/assets/") {
				assetRequests++
			}
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	apiURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	project := testProjectContext(t, githubReleaseTestManifest())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
	_, _, _, err = api.Fetch(context.Background(), *project.Manifest.OPS.Deployment.Artifact.GitHubRelease, "", release.TagName, project)
	if err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("Fetch(tag commit mismatch) error = %v, want mismatch rejection", err)
	}
	if assetRequests != 0 {
		t.Fatalf("asset requests = %d, want no download after a tag mismatch", assetRequests)
	}
}

func TestGitHubReleaseFetchRejectsDuplicateTagAddedBeforeAssetLookup(t *testing.T) {
	commit := strings.Repeat("e", 40)
	archiveName := "invoicerx-" + commit + ".tar.gz"
	release := githubReleaseResponse{TagName: "v2.2.0", Assets: []githubReleaseAsset{
		{ID: json.Number("111"), Name: archiveName, Size: 100},
		{ID: json.Number("112"), Name: archiveName + ".sha256", Size: 80},
	}}
	var listCalls, assetRequests int
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		switch request.URL.Path {
		case "/repos/owner/repository/releases":
			listCalls++
			if listCalls == 1 {
				_ = json.NewEncoder(writer).Encode([]githubReleaseResponse{release})
				return
			}
			_ = json.NewEncoder(writer).Encode([]githubReleaseResponse{release, release})
		case "/repos/owner/repository/git/ref/tags/v2.2.0":
			_ = json.NewEncoder(writer).Encode(githubGitReference{Ref: "refs/tags/v2.2.0", Object: githubGitObject{Type: "commit", SHA: commit}})
		default:
			if strings.Contains(request.URL.Path, "/releases/assets/") {
				assetRequests++
			}
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	apiURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	project := testProjectContext(t, githubReleaseTestManifest())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
	_, _, _, err = api.Fetch(context.Background(), *project.Manifest.OPS.Deployment.Artifact.GitHubRelease, "", release.TagName, project)
	if err == nil || !strings.Contains(err.Error(), "ambiguous") {
		t.Fatalf("Fetch(changed duplicate tags) error = %v, want ambiguous metadata rejection", err)
	}
	if assetRequests != 0 {
		t.Fatalf("asset requests = %d, want no download after duplicate-tag change", assetRequests)
	}
}

func TestGitHubReleaseAPIRejectsTruncatedReleaseList(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, _ *http.Request) {
		writer.Header().Set("Link", `<https://api.github.com/repos/owner/repository/releases?page=2>; rel="next"`)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(writer, `[]`)
	}))
	defer server.Close()
	apiURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
	_, err = api.List(context.Background(), *githubReleaseTestManifest().OPS.Deployment.Artifact.GitHubRelease, "")
	if err == nil || !strings.Contains(err.Error(), "100-release limit") {
		t.Fatalf("List(truncated) error = %v, want bounded-list error", err)
	}
}

type githubRedirectTransport struct {
	location string
	calls    int
	second   *http.Request
}

func (transport *githubRedirectTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	transport.calls++
	header := make(http.Header)
	if transport.calls == 1 {
		header.Set("Location", transport.location)
		return &http.Response{StatusCode: http.StatusFound, Header: header, Body: io.NopCloser(strings.NewReader("")), Request: request}, nil
	}
	transport.second = request.Clone(request.Context())
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader("ok")), ContentLength: 2, Request: request}, nil
}

func TestGitHubAssetRedirectRemovesAuthorizationAndRejectsUnapprovedHost(t *testing.T) {
	apiURL, err := url.Parse("https://api.github.com")
	if err != nil {
		t.Fatal(err)
	}

	allowed := &githubRedirectTransport{location: "https://release-assets.githubusercontent.com/asset"}
	api := &githubReleaseAPI{apiBase: apiURL, client: &http.Client{Transport: allowed}}
	request, err := http.NewRequest(http.MethodGet, api.endpoint("/repos/owner/repository/releases/assets/1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	setGitHubHeaders(request, "", "application/octet-stream")
	response, err := api.secureClient(true).Do(request)
	if err != nil {
		t.Fatalf("approved asset redirect error = %v", err)
	}
	_ = response.Body.Close()
	if allowed.calls != 2 || allowed.second == nil || allowed.second.URL.Host != "release-assets.githubusercontent.com" {
		t.Fatalf("redirect requests = %d, second request = %+v", allowed.calls, allowed.second)
	}
	if got := allowed.second.Header.Get("Authorization"); got != "" {
		t.Fatalf("cross-host asset request retained Authorization header %q", got)
	}

	blocked := &githubRedirectTransport{location: "https://untrusted.example/asset"}
	api.client = &http.Client{Transport: blocked}
	request, err = http.NewRequest(http.MethodGet, api.endpoint("/repos/owner/repository/releases/assets/1"), nil)
	if err != nil {
		t.Fatal(err)
	}
	setGitHubHeaders(request, "", "application/octet-stream")
	if response, err = api.secureClient(true).Do(request); err == nil {
		_ = response.Body.Close()
		t.Fatal("unapproved asset redirect unexpectedly succeeded")
	}
	if blocked.calls != 1 {
		t.Fatalf("unapproved redirect requests = %d, want initial request only", blocked.calls)
	}
}

func TestGitHubReleaseFetchVerifiesInPrivateStageAndPreservesProjectArtifact(t *testing.T) {
	commit := strings.Repeat("c", 40)
	assetsDir := t.TempDir()
	archivePath := makeSourceArchiveFixture(t, assetsDir, commit, commit, "")
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	checksum, err := os.ReadFile(archivePath + ".sha256")
	if err != nil {
		t.Fatal(err)
	}
	archiveName := filepath.Base(archivePath)
	release := githubReleaseResponse{
		TagName:     "v3.0.0",
		PublishedAt: "2026-12-12T20:00:00Z",
		Assets: []githubReleaseAsset{
			{ID: json.Number("201"), Name: archiveName, Size: int64(len(archive))},
			{ID: json.Number("202"), Name: archiveName + ".sha256", Size: int64(len(checksum))},
		},
	}
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		switch request.URL.Path {
		case "/repos/owner/repository/releases":
			writer.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(writer).Encode([]githubReleaseResponse{release})
		case "/repos/owner/repository/git/ref/tags/v3.0.0":
			_ = json.NewEncoder(writer).Encode(githubGitReference{Ref: "refs/tags/v3.0.0", Object: githubGitObject{Type: "commit", SHA: commit}})
		case "/repos/owner/repository/releases/assets/201":
			_, _ = writer.Write(archive)
		case "/repos/owner/repository/releases/assets/202":
			_, _ = writer.Write(checksum)
		default:
			http.NotFound(writer, request)
		}
	}))
	defer server.Close()
	apiURL, err := url.Parse(server.URL)
	if err != nil {
		t.Fatal(err)
	}
	project := testProjectContext(t, githubReleaseTestManifest())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	artifactDir := filepath.Join(project.Dir, "dist", "ops-artifact")
	if err := os.MkdirAll(artifactDir, 0o700); err != nil {
		t.Fatal(err)
	}
	preservedPath := filepath.Join(artifactDir, "preserve.txt")
	if err := os.WriteFile(preservedPath, []byte("existing project artifact"), 0o600); err != nil {
		t.Fatal(err)
	}
	api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
	source := *project.Manifest.OPS.Deployment.Artifact.GitHubRelease
	releaseID, builtArtifact, provenance, err := api.Fetch(context.Background(), source, "", release.TagName, project)
	if err != nil {
		t.Fatalf("Fetch() error = %v", err)
	}
	defer clear(builtArtifact)
	if releaseID != commit {
		t.Fatalf("release ID = %q, want commit %q", releaseID, commit)
	}
	if err := persistFetchedGitHubRelease(project, releaseID, builtArtifact, provenance); err != nil {
		t.Fatalf("persistFetchedGitHubRelease() error = %v", err)
	}
	preserved, err := os.ReadFile(preservedPath)
	if err != nil || string(preserved) != "existing project artifact" {
		t.Fatalf("existing project artifact = %q, err = %v", preserved, err)
	}
	if _, err := os.Stat(filepath.Join(project.Dir, "dist", archiveName)); !os.IsNotExist(err) {
		t.Fatalf("remote archive was copied into the project tree: err = %v", err)
	}
	cached, err := loadBuiltArtifact(project, releaseID)
	if err != nil {
		t.Fatalf("loadBuiltArtifact() error = %v", err)
	}
	defer clear(cached)
	if !bytes.Equal(cached, builtArtifact) {
		t.Fatal("cached artifact differs from the verified staged package")
	}
	plan, err := loadReleasePlan(project, releaseID)
	if err != nil {
		t.Fatalf("loadReleasePlan() error = %v", err)
	}
	if plan.GitHubRelease == nil || plan.GitHubRelease.Repository != source.Repository || plan.GitHubRelease.Tag != release.TagName || plan.GitHubRelease.Commit != commit {
		t.Fatalf("GitHub provenance was not stored in the private release plan: %+v", plan.GitHubRelease)
	}
	digest := sha256.Sum256(archive)
	if plan.GitHubRelease.SHA256 != hex.EncodeToString(digest[:]) {
		t.Fatalf("recorded source digest = %q, want %q", plan.GitHubRelease.SHA256, hex.EncodeToString(digest[:]))
	}
}

func TestSaveBuiltArtifactWithPlanDoesNotOverwritePartialCacheEntry(t *testing.T) {
	project := testProjectContext(t, githubReleaseTestManifest())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	commit := strings.Repeat("d", 40)
	directory, err := builtArtifactDirectory(project)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	checksumPath := filepath.Join(directory, commit+".tar.gz.sha256")
	if err := os.WriteFile(checksumPath, []byte("preserve partial entry"), 0o600); err != nil {
		t.Fatal(err)
	}
	provenance := GitHubReleaseProvenance{
		Repository: "owner/repository", Tag: "v4.0.0", Asset: "invoicerx-" + commit + ".tar.gz",
		Commit: commit, SHA256: strings.Repeat("e", 64), FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}
	if err := saveBuiltArtifactWithGitHubProvenance(project, commit, []byte("new artifact"), provenance); err == nil {
		t.Fatal("saveBuiltArtifactWithGitHubProvenance() overwrote an incomplete cache entry")
	}
	contents, err := os.ReadFile(checksumPath)
	if err != nil || string(contents) != "preserve partial entry" {
		t.Fatalf("pre-existing cache checksum = %q, err = %v", contents, err)
	}
	if _, err := os.Stat(filepath.Join(directory, commit+".tar.gz")); !os.IsNotExist(err) {
		t.Fatalf("archive was created despite partial cache collision: err = %v", err)
	}
}

type githubReleaseMenuTestClient struct{}

func (githubReleaseMenuTestClient) Call(context.Context, AdapterRequest) (AdapterResponse, error) {
	return AdapterResponse{Version: AdapterProtocolVersion}, nil
}

func (githubReleaseMenuTestClient) ListReleases(context.Context, ProjectContext) ([]ReleaseRecord, error) {
	return nil, nil
}

func (githubReleaseMenuTestClient) CleanupReleases(context.Context, ProjectContext, []string) error {
	return nil
}

func (githubReleaseMenuTestClient) ListRemoteGitHubReleases(context.Context, ProjectContext) ([]RemoteGitHubRelease, error) {
	return nil, nil
}

func (githubReleaseMenuTestClient) FetchRemoteGitHubRelease(context.Context, ProjectContext, string) (string, error) {
	return "", nil
}

func TestProjectMenuSeparatesInstalledAndRemoteGitHubReleaseInventories(t *testing.T) {
	project := testProjectContext(t, githubReleaseTestManifest())
	ui := &fakeSetupUI{interactive: true}
	if err := RunProjectMenu(context.Background(), project, githubReleaseMenuTestClient{}, ui); err != nil {
		t.Fatalf("RunProjectMenu() error = %v", err)
	}
	if len(ui.menus) != 1 {
		t.Fatalf("menu screens = %d, want one menu", len(ui.menus))
	}
	menu := ui.menus[0]
	for _, label := range []string{
		"List code releases",
		"List remote GitHub Releases",
		"Fetch a GitHub Release to the local OPS cache",
	} {
		if !strings.Contains(menu, label) {
			t.Errorf("menu is missing %q: %s", label, menu)
		}
	}
}

func TestGitHubReleaseFetchRejectsUnverifiedAssetsWithoutCaching(t *testing.T) {
	commit := strings.Repeat("f", 40)
	for _, testCase := range []struct {
		name                   string
		includeChecksumAsset   bool
		malformedChecksum      bool
		mismatchedChecksum     bool
		missingInnerManifest   bool
		malformedInnerManifest bool
		tamperFile             string
		releaseID              string
		wantError              string
	}{
		{name: "missing checksum asset", wantError: "not available"},
		{name: "malformed checksum digest", includeChecksumAsset: true, malformedChecksum: true, wantError: "invalid format"},
		{name: "mismatched outer checksum", includeChecksumAsset: true, mismatchedChecksum: true, wantError: "does not match its checksum sidecar"},
		{name: "missing embedded checksum manifest", includeChecksumAsset: true, missingInnerManifest: true, wantError: "read imported inner checksum manifest"},
		{name: "malformed embedded checksum manifest", includeChecksumAsset: true, malformedInnerManifest: true, wantError: "inner checksum manifest has an invalid line"},
		{name: "mismatched embedded checksum", includeChecksumAsset: true, tamperFile: "bin/invoicerx", wantError: "inner checksum does not match"},
		{name: "mismatched embedded release ID", includeChecksumAsset: true, releaseID: strings.Repeat("e", 40), wantError: "release ID does not match"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			projectDir := t.TempDir()
			archiveReleaseID := testCase.releaseID
			if archiveReleaseID == "" {
				archiveReleaseID = commit
			}
			archivePath := makeSourceArchiveFixture(t, projectDir, commit, archiveReleaseID, testCase.tamperFile)
			if testCase.missingInnerManifest || testCase.malformedInnerManifest {
				rewriteSourceArchiveFixture(t, archivePath, func(entries []tarEntry) []tarEntry {
					rewritten := make([]tarEntry, 0, len(entries))
					for _, entry := range entries {
						if entry.name == "./SHA256SUMS" {
							if testCase.missingInnerManifest {
								continue
							}
							entry.body = []byte("not-a-digest  bin/invoicerx\n")
						}
						rewritten = append(rewritten, entry)
					}
					return rewritten
				})
			}
			archive, err := os.ReadFile(archivePath)
			if err != nil {
				t.Fatal(err)
			}
			checksum, err := os.ReadFile(archivePath + ".sha256")
			if err != nil {
				t.Fatal(err)
			}
			archiveName := filepath.Base(archivePath)
			if testCase.malformedChecksum {
				checksum = []byte(fmt.Sprintf("not-a-digest  %s\n", archiveName))
			}
			if testCase.mismatchedChecksum {
				digest := sha256.Sum256(archive)
				wrong := hex.EncodeToString(digest[:])
				if wrong[0] == '0' {
					wrong = "1" + wrong[1:]
				} else {
					wrong = "0" + wrong[1:]
				}
				checksum = []byte(fmt.Sprintf("%s  %s\n", wrong, archiveName))
			}

			release := githubReleaseResponse{TagName: "v5.0.0", Assets: []githubReleaseAsset{
				{ID: json.Number("301"), Name: archiveName, Size: int64(len(archive))},
			}}
			if testCase.includeChecksumAsset {
				release.Assets = append(release.Assets, githubReleaseAsset{
					ID: json.Number("302"), Name: archiveName + ".sha256", Size: int64(len(checksum)),
				})
			}
			var assetRequests int
			server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
				switch request.URL.Path {
				case "/repos/owner/repository/releases":
					writer.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(writer).Encode([]githubReleaseResponse{release})
				case "/repos/owner/repository/git/ref/tags/v5.0.0":
					_ = json.NewEncoder(writer).Encode(githubGitReference{Ref: "refs/tags/v5.0.0", Object: githubGitObject{Type: "commit", SHA: commit}})
				case "/repos/owner/repository/releases/assets/301":
					assetRequests++
					_, _ = writer.Write(archive)
				case "/repos/owner/repository/releases/assets/302":
					assetRequests++
					_, _ = writer.Write(checksum)
				default:
					http.NotFound(writer, request)
				}
			}))
			defer server.Close()
			apiURL, err := url.Parse(server.URL)
			if err != nil {
				t.Fatal(err)
			}
			project := testProjectContext(t, githubReleaseTestManifest())
			t.Setenv("XDG_CACHE_HOME", t.TempDir())
			api := &githubReleaseAPI{apiBase: apiURL, client: server.Client()}
			_, fetchedArtifact, _, err := api.Fetch(context.Background(), *project.Manifest.OPS.Deployment.Artifact.GitHubRelease, "", "v5.0.0", project)
			if len(fetchedArtifact) > 0 {
				clear(fetchedArtifact)
				t.Fatal("unverified release returned an artifact")
			}
			if err == nil || !strings.Contains(err.Error(), testCase.wantError) {
				t.Fatalf("Fetch() error = %v, want %q", err, testCase.wantError)
			}
			if !testCase.includeChecksumAsset && assetRequests != 0 {
				t.Fatalf("asset requests without a checksum asset = %d, want 0", assetRequests)
			}
			cached, exists, err := loadBuiltArtifactIfPresent(project, commit)
			if err != nil {
				t.Fatalf("loadBuiltArtifactIfPresent() error = %v", err)
			}
			if exists {
				clear(cached)
				t.Fatal("unverified release was persisted in the local OPS cache")
			}
			if _, err := os.Stat(filepath.Join(project.Dir, "dist", "ops-artifact")); !os.IsNotExist(err) {
				t.Fatalf("unverified release was imported into the project tree: err = %v", err)
			}
		})
	}
}
