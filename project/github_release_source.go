package project

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const (
	maxGitHubReleaseListBytes = 8 << 20
	maxGitHubReleaseCount     = 100
	maxGitHubReleaseAssets    = 200
	maxGitHubTagObjectBytes   = 1 << 20
	maxGitHubTagDepth         = 5
	githubReleaseAPIHost      = "api.github.com"
)

var githubRepositoryPartPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,100}$`)

// RemoteGitHubRelease is a sanitized remote inventory item. It is separate from
// OPS-managed installed-release inventory on the VPS.
type RemoteGitHubRelease struct {
	Tag          string
	PublishedAt  string
	Commit       string
	AssetName    string
	AssetBytes   int64
	ChecksumName string
	Fetchable    bool
	Status       string
}

// GitHubReleaseSourceClient supports explicit remote discovery and local fetch.
type GitHubReleaseSourceClient interface {
	ListRemoteGitHubReleases(context.Context, ProjectContext) ([]RemoteGitHubRelease, error)
	FetchRemoteGitHubRelease(context.Context, ProjectContext, string) (string, error)
}

// GitHubReleaseRemote is the injectable HTTP boundary used by the VPS adapter.
type GitHubReleaseRemote interface {
	List(context.Context, GitHubReleaseSourceSpec, string) ([]RemoteGitHubRelease, error)
	Fetch(context.Context, GitHubReleaseSourceSpec, string, string, ProjectContext) (string, []byte, GitHubReleaseProvenance, error)
}

// GitHubReleaseProvenance records the public source identity and verified outer
// archive digest in the private local release plan. It contains no credentials.
type GitHubReleaseProvenance struct {
	Repository string `json:"repository"`
	Tag        string `json:"tag"`
	Asset      string `json:"asset"`
	Commit     string `json:"commit"`
	SHA256     string `json:"sha256"`
	FetchedAt  string `json:"fetched_at"`
}

type githubReleaseAPI struct {
	apiBase *url.URL
	client  *http.Client
}

type githubReleaseResponse struct {
	TagName     string               `json:"tag_name"`
	Draft       bool                 `json:"draft"`
	PublishedAt string               `json:"published_at"`
	Assets      []githubReleaseAsset `json:"assets"`
}

type githubReleaseAsset struct {
	ID   json.Number `json:"id"`
	Name string      `json:"name"`
	Size int64       `json:"size"`
}

type githubGitObject struct {
	Type string `json:"type"`
	SHA  string `json:"sha"`
}

type githubGitReference struct {
	Ref    string          `json:"ref"`
	Object githubGitObject `json:"object"`
}

type githubAnnotatedTag struct {
	Object githubGitObject `json:"object"`
}

func validateGitHubReleaseSource(source *GitHubReleaseSourceSpec, settings map[string]Setting) error {
	if source == nil {
		return nil
	}
	if err := validateGitHubReleaseSourceShape(*source); err != nil {
		return err
	}
	if !manifestIDPattern.MatchString(source.TokenSetting) {
		return fmt.Errorf("ops.deployment.artifact.github_release.token_setting must reference a declared secret setup setting")
	}
	setting, exists := settings[source.TokenSetting]
	if !exists || !setting.Secret {
		return fmt.Errorf("ops.deployment.artifact.github_release.token_setting must reference a declared secret setup setting")
	}
	return nil
}

func validateGitHubReleaseSourceShape(source GitHubReleaseSourceSpec) error {
	parts := strings.Split(source.Repository, "/")
	if len(parts) != 2 || !githubRepositoryPartPattern.MatchString(parts[0]) || !githubRepositoryPartPattern.MatchString(parts[1]) || parts[0] == "." || parts[1] == "." || parts[0] == ".." || parts[1] == ".." {
		return fmt.Errorf("GitHub Release repository must be OWNER/REPO")
	}
	if err := validateGitHubAssetPattern(source.ArchiveAssetPattern); err != nil {
		return fmt.Errorf("GitHub Release archive asset pattern is invalid")
	}
	return nil
}

func validateGitHubAssetPattern(pattern string) error {
	if strings.Count(pattern, "{commit}") != 1 || strings.ContainsAny(pattern, "/\\") || hasControlCharacters(pattern) {
		return fmt.Errorf("must be one filename containing exactly one {commit} placeholder")
	}
	probe := strings.Replace(pattern, "{commit}", strings.Repeat("a", 40), 1)
	if strings.ContainsAny(probe, "{}") || probe == "." || probe == ".." || strings.TrimSpace(probe) != probe || len(probe) > 255 {
		return fmt.Errorf("must be a safe filename with exactly one commit placeholder")
	}
	return nil
}

func (client VPSAdapterClient) githubReleaseRemote() GitHubReleaseRemote {
	if client.GitHubReleaseSource != nil {
		return client.GitHubReleaseSource
	}
	return newGitHubReleaseAPI()
}

func (client VPSAdapterClient) githubReleaseToken(ctx context.Context, project ProjectContext) (string, GitHubReleaseSourceSpec, error) {
	if err := project.Validate(); err != nil {
		return "", GitHubReleaseSourceSpec{}, err
	}
	if project.Manifest.OPS.Deployment == nil || project.Manifest.OPS.Deployment.Artifact.GitHubRelease == nil {
		return "", GitHubReleaseSourceSpec{}, fmt.Errorf("GitHub Release source is not configured for this project")
	}
	source := *project.Manifest.OPS.Deployment.Artifact.GitHubRelease
	store, err := client.projectSecretStore(project)
	if err != nil {
		return "", GitHubReleaseSourceSpec{}, err
	}
	token, found, err := store.Get(ctx, source.TokenSetting)
	if err != nil {
		return "", GitHubReleaseSourceSpec{}, fmt.Errorf("read GitHub Release access token from the native secret store")
	}
	if !found || strings.TrimSpace(token) == "" {
		return "", GitHubReleaseSourceSpec{}, fmt.Errorf("GitHub Release access token is not configured in the native secret store")
	}
	return token, source, nil
}

func (client VPSAdapterClient) ListRemoteGitHubReleases(ctx context.Context, project ProjectContext) ([]RemoteGitHubRelease, error) {
	token, source, err := client.githubReleaseToken(ctx, project)
	if err != nil {
		return nil, err
	}
	return client.githubReleaseRemote().List(ctx, source, token)
}

func (client VPSAdapterClient) FetchRemoteGitHubRelease(ctx context.Context, project ProjectContext, tag string) (string, error) {
	token, source, err := client.githubReleaseToken(ctx, project)
	if err != nil {
		return "", err
	}
	remoteID, artifact, provenance, err := client.githubReleaseRemote().Fetch(ctx, source, token, tag, project)
	if err != nil {
		return "", err
	}
	defer clear(artifact)
	return remoteID, persistFetchedGitHubRelease(project, remoteID, artifact, provenance)
}

func newGitHubReleaseAPI() *githubReleaseAPI {
	base, _ := url.Parse("https://" + githubReleaseAPIHost)
	return &githubReleaseAPI{apiBase: base, client: &http.Client{Timeout: 45 * time.Second}}
}

func (api *githubReleaseAPI) secureClient(allowAssetRedirects bool) *http.Client {
	client := *api.client
	client.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 4 || request.URL == nil || request.URL.User != nil || request.URL.Scheme != api.apiBase.Scheme {
			return fmt.Errorf("GitHub redirect rejected")
		}
		if request.URL.Host != api.apiBase.Host {
			if !allowAssetRedirects || !githubAssetRedirectHost(request.URL.Hostname()) || request.URL.Port() != "" && request.URL.Port() != "443" {
				return fmt.Errorf("GitHub redirect rejected")
			}
			request.Header.Del("Authorization")
			request.Header.Del("Cookie")
			request.Header.Del("Proxy-Authorization")
		}
		return nil
	}
	return &client
}

func githubAssetRedirectHost(host string) bool {
	switch strings.ToLower(host) {
	case "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-cloud.s3.amazonaws.com":
		return true
	default:
		return false
	}
}

func (api *githubReleaseAPI) List(ctx context.Context, source GitHubReleaseSourceSpec, token string) ([]RemoteGitHubRelease, error) {
	if err := validateGitHubReleaseSourceShape(source); err != nil {
		return nil, fmt.Errorf("GitHub Release source configuration is invalid")
	}
	endpoint := api.endpoint("/repos/" + source.Repository + "/releases?per_page=100")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, fmt.Errorf("prepare GitHub Release request")
	}
	setGitHubHeaders(request, token, "application/vnd.github+json")
	response, err := api.secureClient(false).Do(request)
	if err != nil {
		return nil, fmt.Errorf("GitHub Release list request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, githubResponseError(response.StatusCode)
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Link")), `rel="next"`) {
		return nil, fmt.Errorf("GitHub Release list exceeds the 100-release limit")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxGitHubReleaseListBytes+1))
	if err != nil || len(body) > maxGitHubReleaseListBytes {
		return nil, fmt.Errorf("GitHub Release list response exceeds the size limit")
	}
	defer clear(body)
	var releases []githubReleaseResponse
	if err := json.Unmarshal(body, &releases); err != nil || len(releases) > maxGitHubReleaseCount {
		return nil, fmt.Errorf("GitHub Release list response is invalid or exceeds the release limit")
	}
	return summarizeGitHubReleases(releases, source)
}

func summarizeGitHubReleases(releases []githubReleaseResponse, source GitHubReleaseSourceSpec) ([]RemoteGitHubRelease, error) {
	pattern, err := githubAssetRegexp(source.ArchiveAssetPattern)
	if err != nil {
		return nil, fmt.Errorf("GitHub Release asset configuration is invalid")
	}
	result := make([]RemoteGitHubRelease, 0, len(releases))
	for _, release := range releases {
		if release.Draft || strings.TrimSpace(release.TagName) == "" || hasControlCharacters(release.TagName) || len(release.TagName) > 200 || len(release.Assets) > maxGitHubReleaseAssets {
			continue
		}
		entry := RemoteGitHubRelease{Tag: release.TagName, PublishedAt: release.PublishedAt, Status: "No compatible archive and SHA-256 sidecar"}
		var archive *githubReleaseAsset
		var checksum *githubReleaseAsset
		for index := range release.Assets {
			asset := &release.Assets[index]
			if asset.Name == "" || hasControlCharacters(asset.Name) || asset.Size < 0 {
				continue
			}
			if matches := pattern.FindStringSubmatch(asset.Name); len(matches) == 2 && gitCommitPattern.MatchString(matches[1]) {
				if archive != nil {
					archive = nil
					break
				}
				archive = asset
			}
		}
		if archive != nil {
			for index := range release.Assets {
				asset := &release.Assets[index]
				if asset.Name == archive.Name+".sha256" {
					if checksum != nil {
						checksum = nil
						break
					}
					checksum = asset
				}
			}
			if checksum != nil && archive.Size > 0 && archive.Size <= maxDeploymentArtifactBytes && checksum.Size > 0 && checksum.Size <= 4096 {
				entry.Commit = pattern.FindStringSubmatch(archive.Name)[1]
				entry.AssetName = archive.Name
				entry.AssetBytes = archive.Size
				entry.ChecksumName = checksum.Name
				entry.Fetchable = true
				entry.Status = "Compatible archive and SHA-256 sidecar"
			}
		}
		result = append(result, entry)
	}
	return result, nil
}

func githubAssetRegexp(assetPattern string) (*regexp.Regexp, error) {
	if err := validateGitHubAssetPattern(assetPattern); err != nil {
		return nil, err
	}
	parts := strings.Split(assetPattern, "{commit}")
	return regexp.Compile("^" + regexp.QuoteMeta(parts[0]) + `([0-9a-f]{40,64})` + regexp.QuoteMeta(parts[1]) + "$")
}

func (api *githubReleaseAPI) Fetch(ctx context.Context, source GitHubReleaseSourceSpec, token, tag string, project ProjectContext) (string, []byte, GitHubReleaseProvenance, error) {
	releases, err := api.List(ctx, source, token)
	if err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	var selected *RemoteGitHubRelease
	matchingTags := 0
	for index := range releases {
		if releases[index].Tag == tag {
			selected = &releases[index]
			matchingTags++
		}
	}
	if selected == nil || matchingTags != 1 || !selected.Fetchable {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("selected GitHub Release is not available with the configured verified asset pair")
	}
	releaseID := selected.Commit
	if err := project.Validate(); err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil || deployment.Artifact.GitHubRelease == nil {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("GitHub Release source is not configured for this project")
	}
	configuredSource := deployment.Artifact.GitHubRelease
	if configuredSource.Repository != source.Repository || configuredSource.ArchiveAssetPattern != source.ArchiveAssetPattern {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("GitHub Release source does not match the validated project manifest")
	}
	if existing, exists, err := loadBuiltArtifactIfPresent(project, releaseID); err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	} else if exists {
		clear(existing)
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("verified release is already present in the local OPS cache")
	}
	tagCommit, err := api.resolveTagCommit(ctx, source, token, tag)
	if err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	if tagCommit != releaseID {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("GitHub Release asset commit does not match the commit referenced by its tag")
	}
	archiveAssetID, checksumAssetID, err := api.findAssetIDs(ctx, source, token, tag, selected.AssetName, selected.ChecksumName)
	if err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	temporaryDir, err := os.MkdirTemp("", "nexss-ops-github-release-")
	if err != nil {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("create private GitHub Release staging directory")
	}
	defer os.RemoveAll(temporaryDir)
	if err := os.Chmod(temporaryDir, 0o700); err != nil {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("secure GitHub Release staging directory")
	}
	archivePath := filepath.Join(temporaryDir, selected.AssetName)
	checksumPath := archivePath + ".sha256"
	if err := api.downloadAsset(ctx, source, token, archiveAssetID, archivePath, maxDeploymentArtifactBytes); err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	if err := api.downloadAsset(ctx, source, token, checksumAssetID, checksumPath, 4096); err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	archiveData, err := readVerifiedSourceArchive(archivePath)
	if err != nil {
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("remote GitHub Release archive failed OPS source verification: %w", err)
	}
	outerDigest := sha256.Sum256(archiveData)
	stageProject := filepath.Join(temporaryDir, "project")
	if err := os.Mkdir(stageProject, 0o700); err != nil {
		clear(archiveData)
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("create isolated GitHub Release import directory")
	}
	stageArtifact := ArtifactSpec{Path: "artifact", ExecutableFiles: append([]string(nil), deployment.Artifact.ExecutableFiles...)}
	if err := importSourceArchive(ctx, stageProject, stageArtifact, archivePath, releaseID); err != nil {
		clear(archiveData)
		return "", nil, GitHubReleaseProvenance{}, fmt.Errorf("remote GitHub Release archive failed OPS source verification: %w", err)
	}
	artifact, err := packageArtifact(stageProject, stageArtifact)
	clear(archiveData)
	if err != nil {
		return "", nil, GitHubReleaseProvenance{}, err
	}
	provenance := GitHubReleaseProvenance{
		Repository: source.Repository, Tag: tag, Asset: selected.AssetName,
		Commit: releaseID, SHA256: hex.EncodeToString(outerDigest[:]), FetchedAt: time.Now().UTC().Format(time.RFC3339),
	}
	return releaseID, artifact, provenance, nil
}

func (api *githubReleaseAPI) resolveTagCommit(ctx context.Context, source GitHubReleaseSourceSpec, token, tag string) (string, error) {
	if tag == "" || len(tag) > 200 || hasControlCharacters(tag) {
		return "", fmt.Errorf("GitHub Release tag is invalid")
	}
	refPath := "/repos/" + source.Repository + "/git/ref/tags/" + url.PathEscape(tag)
	var reference githubGitReference
	if err := api.getTagMetadata(ctx, token, refPath, &reference); err != nil {
		return "", err
	}
	if reference.Ref != "refs/tags/"+tag || !gitCommitPattern.MatchString(reference.Object.SHA) {
		return "", fmt.Errorf("GitHub Release tag reference is invalid")
	}
	object := reference.Object
	seen := make(map[string]struct{})
	for depth := 0; depth < maxGitHubTagDepth; depth++ {
		switch object.Type {
		case "commit":
			if !gitCommitPattern.MatchString(object.SHA) {
				return "", fmt.Errorf("GitHub Release tag commit is invalid")
			}
			return object.SHA, nil
		case "tag":
			if !gitCommitPattern.MatchString(object.SHA) {
				return "", fmt.Errorf("GitHub annotated tag object is invalid")
			}
			if _, exists := seen[object.SHA]; exists {
				return "", fmt.Errorf("GitHub annotated tag chain contains a cycle")
			}
			seen[object.SHA] = struct{}{}
			var annotated githubAnnotatedTag
			tagObjectPath := "/repos/" + source.Repository + "/git/tags/" + object.SHA
			if err := api.getTagMetadata(ctx, token, tagObjectPath, &annotated); err != nil {
				return "", err
			}
			object = annotated.Object
		default:
			return "", fmt.Errorf("GitHub Release tag does not resolve to a commit")
		}
	}
	return "", fmt.Errorf("GitHub annotated tag chain exceeds the resolution limit")
}

func (api *githubReleaseAPI) getTagMetadata(ctx context.Context, token, path string, destination any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, api.endpoint(path), nil)
	if err != nil {
		return fmt.Errorf("prepare GitHub tag reference request")
	}
	setGitHubHeaders(request, token, "application/vnd.github+json")
	response, err := api.secureClient(false).Do(request)
	if err != nil {
		return fmt.Errorf("GitHub tag reference request failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return githubResponseError(response.StatusCode)
	}
	if response.ContentLength > maxGitHubTagObjectBytes {
		return fmt.Errorf("GitHub tag reference response exceeds the size limit")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxGitHubTagObjectBytes+1))
	if err != nil || len(body) > maxGitHubTagObjectBytes {
		clear(body)
		return fmt.Errorf("GitHub tag reference response exceeds the size limit")
	}
	defer clear(body)
	if err := json.Unmarshal(body, destination); err != nil {
		return fmt.Errorf("GitHub tag reference response is invalid")
	}
	return nil
}

func (api *githubReleaseAPI) findAssetIDs(ctx context.Context, source GitHubReleaseSourceSpec, token, tag, archiveName, checksumName string) (uint64, uint64, error) {
	endpoint := api.endpoint("/repos/" + source.Repository + "/releases?per_page=100")
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("prepare GitHub Release asset lookup")
	}
	setGitHubHeaders(request, token, "application/vnd.github+json")
	response, err := api.secureClient(false).Do(request)
	if err != nil {
		return 0, 0, fmt.Errorf("GitHub Release asset lookup failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return 0, 0, githubResponseError(response.StatusCode)
	}
	if strings.Contains(strings.ToLower(response.Header.Get("Link")), `rel="next"`) {
		return 0, 0, fmt.Errorf("GitHub Release asset lookup exceeds the 100-release limit")
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxGitHubReleaseListBytes+1))
	if err != nil || len(body) > maxGitHubReleaseListBytes {
		return 0, 0, fmt.Errorf("GitHub Release asset lookup exceeds the size limit")
	}
	defer clear(body)
	var releases []githubReleaseResponse
	if err := json.Unmarshal(body, &releases); err != nil || len(releases) > maxGitHubReleaseCount {
		return 0, 0, fmt.Errorf("GitHub Release asset lookup response is invalid")
	}
	var archiveID, checksumID uint64
	matchingReleases := 0
	for _, release := range releases {
		if release.Draft || release.TagName != tag {
			continue
		}
		matchingReleases++
		if matchingReleases > 1 || len(release.Assets) > maxGitHubReleaseAssets {
			return 0, 0, fmt.Errorf("GitHub Release tag or asset list is ambiguous")
		}
		for _, asset := range release.Assets {
			if asset.Name != archiveName && asset.Name != checksumName {
				continue
			}
			id, parseErr := strconv.ParseUint(asset.ID.String(), 10, 64)
			if parseErr != nil || id == 0 {
				return 0, 0, fmt.Errorf("GitHub Release contains an invalid asset identifier")
			}
			if asset.Name == archiveName {
				if archiveID != 0 {
					return 0, 0, fmt.Errorf("GitHub Release contains duplicate archive assets")
				}
				archiveID = id
			} else {
				if checksumID != 0 {
					return 0, 0, fmt.Errorf("GitHub Release contains duplicate checksum assets")
				}
				checksumID = id
			}
		}
	}
	if matchingReleases == 1 && archiveID != 0 && checksumID != 0 {
		return archiveID, checksumID, nil
	}
	return 0, 0, fmt.Errorf("selected GitHub Release assets changed before download")
}

func (api *githubReleaseAPI) downloadAsset(ctx context.Context, source GitHubReleaseSourceSpec, token string, assetID uint64, destination string, maximum int64) error {
	requestURL := api.endpoint(fmt.Sprintf("/repos/%s/releases/assets/%d", source.Repository, assetID))
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, requestURL, nil)
	if err != nil {
		return fmt.Errorf("prepare GitHub Release asset download")
	}
	setGitHubHeaders(request, token, "application/octet-stream")
	response, err := api.secureClient(true).Do(request)
	if err != nil {
		return fmt.Errorf("GitHub Release asset download failed")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return githubResponseError(response.StatusCode)
	}
	if response.ContentLength > maximum {
		return fmt.Errorf("GitHub Release asset exceeds the configured size limit")
	}
	file, err := os.OpenFile(destination, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("create private GitHub Release asset file")
	}
	written, copyErr := io.Copy(file, io.LimitReader(response.Body, maximum+1))
	syncErr := file.Sync()
	closeErr := file.Close()
	if copyErr != nil || syncErr != nil || closeErr != nil {
		_ = os.Remove(destination)
		return fmt.Errorf("write GitHub Release asset")
	}
	if written <= 0 || written > maximum || response.ContentLength >= 0 && written != response.ContentLength {
		_ = os.Remove(destination)
		return fmt.Errorf("GitHub Release asset size does not match its metadata")
	}
	return nil
}

func (api *githubReleaseAPI) endpoint(pathAndQuery string) string {
	base := *api.apiBase
	relative, _ := url.Parse(pathAndQuery)
	return base.ResolveReference(relative).String()
}

func setGitHubHeaders(request *http.Request, token, accept string) {
	request.Header.Set("Accept", accept)
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	request.Header.Set("User-Agent", "nexss-ops")
}

func githubResponseError(status int) error {
	switch status {
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("GitHub rejected the configured release-source access or rate limit")
	case http.StatusNotFound:
		return fmt.Errorf("configured private GitHub repository or release was not found or is not accessible")
	default:
		return fmt.Errorf("GitHub Release request returned HTTP %d", status)
	}
}

func persistFetchedGitHubRelease(project ProjectContext, releaseID string, artifact []byte, provenance GitHubReleaseProvenance) error {
	deployment := project.Manifest.OPS.Deployment
	if deployment == nil || deployment.Artifact.GitHubRelease == nil {
		return fmt.Errorf("GitHub Release source is not configured for this project")
	}
	if len(artifact) == 0 || len(artifact) > maxDeploymentArtifactBytes+(16<<20) {
		return fmt.Errorf("verified GitHub Release artifact is empty or exceeds the local artifact limit")
	}
	if existing, exists, err := loadBuiltArtifactIfPresent(project, releaseID); err != nil {
		return err
	} else if exists {
		defer clear(existing)
		if len(existing) != len(artifact) || sha256.Sum256(existing) != sha256.Sum256(artifact) {
			return fmt.Errorf("commit-addressed local release already exists with different contents")
		}
		return fmt.Errorf("verified release is already present in the local OPS cache")
	}
	if err := saveBuiltArtifactWithGitHubProvenance(project, releaseID, artifact, provenance); err != nil {
		return err
	}
	return nil
}

func saveBuiltArtifactWithGitHubProvenance(project ProjectContext, releaseID string, artifact []byte, provenance GitHubReleaseProvenance) error {
	if !safeReleaseIDPattern.MatchString(releaseID) || !validGitHubProvenance(provenance, releaseID) {
		return fmt.Errorf("GitHub Release provenance is invalid")
	}
	return saveBuiltArtifactWithPlan(project, releaseID, artifact, &provenance)
}

func validGitHubProvenance(provenance GitHubReleaseProvenance, releaseID string) bool {
	parts := strings.Split(provenance.Repository, "/")
	if len(parts) != 2 || !githubRepositoryPartPattern.MatchString(parts[0]) || !githubRepositoryPartPattern.MatchString(parts[1]) {
		return false
	}
	return provenance.Tag != "" && len(provenance.Tag) <= 200 && !hasControlCharacters(provenance.Tag) &&
		provenance.Commit == releaseID && gitCommitPattern.MatchString(provenance.Commit) &&
		provenance.Asset != "" && !strings.ContainsAny(provenance.Asset, "/\\") && !hasControlCharacters(provenance.Asset) &&
		isSHA256Digest(provenance.SHA256) && provenance.FetchedAt != ""
}

// RunRemoteGitHubReleaseList displays the remote source inventory only; it does
// not read OPS-managed installed releases from a VPS.
func RunRemoteGitHubReleaseList(ctx context.Context, project ProjectContext, client GitHubReleaseSourceClient, ui SetupUI) error {
	if err := validateGitHubReleaseRunInputs(project, client, ui); err != nil {
		return err
	}
	releases, err := client.ListRemoteGitHubReleases(ctx, project)
	if err != nil {
		return err
	}
	if len(releases) == 0 {
		ui.Info("No published GitHub Releases were found.")
		return nil
	}
	var lines []string
	for _, release := range releases {
		line := release.Tag
		if release.Commit != "" {
			line += " — " + release.Commit
		}
		if release.AssetName != "" {
			line += " — " + release.AssetName + " (" + strconv.FormatInt(release.AssetBytes, 10) + " bytes)"
		}
		line += " — " + release.Status
		lines = append(lines, line)
	}
	ui.Info(strings.Join(lines, "\n"))
	return nil
}

// RunRemoteGitHubReleaseFetch imports a verified release to the private local
// OPS cache. It never uploads or activates the release.
func RunRemoteGitHubReleaseFetch(ctx context.Context, project ProjectContext, client GitHubReleaseSourceClient, ui SetupUI) error {
	if err := validateGitHubReleaseRunInputs(project, client, ui); err != nil {
		return err
	}
	releases, err := client.ListRemoteGitHubReleases(ctx, project)
	if err != nil {
		return err
	}
	fetchable := make([]RemoteGitHubRelease, 0, len(releases))
	for _, release := range releases {
		if release.Fetchable {
			fetchable = append(fetchable, release)
		}
	}
	if len(fetchable) == 0 {
		return fmt.Errorf("no published GitHub Release has the configured archive and checksum assets")
	}
	options := make([]string, len(fetchable))
	for index, release := range fetchable {
		options[index] = release.Tag + " — " + release.Commit + " — " + release.AssetName
	}
	choice, err := ui.Select("Select a remote GitHub Release to fetch into the local OPS cache", options)
	if errors.Is(err, io.EOF) || choice == 0 && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read remote GitHub Release selection")
	}
	if choice < 1 || choice > len(fetchable) {
		return fmt.Errorf("remote GitHub Release selection is invalid")
	}
	selected := fetchable[choice-1]
	confirmed, err := ui.Confirm(fmt.Sprintf("Fetch %s from %s and verify/import it into the local OPS cache? This will not upload or activate it.", selected.Tag, project.Manifest.OPS.Deployment.Artifact.GitHubRelease.Repository))
	if errors.Is(err, io.EOF) || !confirmed && err == nil {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read GitHub Release fetch confirmation")
	}
	releaseID, err := client.FetchRemoteGitHubRelease(ctx, project, selected.Tag)
	if err != nil {
		return err
	}
	ui.Success("Verified GitHub Release " + selected.Tag + " is available locally as " + releaseID + "; no upload or activation was performed.")
	return nil
}

func validateGitHubReleaseRunInputs(project ProjectContext, client GitHubReleaseSourceClient, ui SetupUI) error {
	if err := project.Validate(); err != nil {
		return err
	}
	if project.Manifest.OPS.Deployment == nil || project.Manifest.OPS.Deployment.Artifact.GitHubRelease == nil {
		return fmt.Errorf("GitHub Release source is not configured for this project")
	}
	if client == nil || ui == nil {
		return fmt.Errorf("GitHub Release client and UI are required")
	}
	if !ui.Interactive() {
		return fmt.Errorf("remote GitHub Release actions require an interactive terminal")
	}
	return nil
}
