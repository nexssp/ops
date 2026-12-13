package project

import (
	"archive/tar"
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

const sourceArchiveCommitMarker = "{commit}"

var gitCommitPattern = regexp.MustCompile(`^[0-9a-f]{40,64}$`)

func validateSourceArchivePattern(pattern, artifactPath string) error {
	if strings.Count(pattern, sourceArchiveCommitMarker) != 1 {
		return fmt.Errorf("must contain exactly one %s placeholder", sourceArchiveCommitMarker)
	}
	probe := strings.Replace(pattern, sourceArchiveCommitMarker, strings.Repeat("a", 40), 1)
	if strings.ContainsAny(probe, "{}") {
		return fmt.Errorf("must not contain unsupported placeholders")
	}
	if err := validateProjectRelativePath(probe, false); err != nil {
		return err
	}
	if pathsOverlap(path.Clean(probe), path.Clean(artifactPath)) {
		return fmt.Errorf("must not overlap the artifact directory")
	}
	return nil
}

func pathsOverlap(first, second string) bool {
	return first == second || strings.HasPrefix(first, second+"/") || strings.HasPrefix(second, first+"/")
}

func resolveSourceArchive(ctx context.Context, projectDir, pattern string) (string, string, error) {
	command := exec.CommandContext(ctx, "git", "-C", projectDir, "rev-parse", "--verify", "HEAD")
	output, err := command.Output()
	if err != nil {
		return "", "", fmt.Errorf("resolve source archive commit with git")
	}
	commitID := strings.TrimSpace(string(output))
	if !gitCommitPattern.MatchString(commitID) {
		return "", "", fmt.Errorf("git returned an unsupported source commit identifier")
	}
	archivePath := strings.Replace(pattern, sourceArchiveCommitMarker, commitID, 1)
	if err := validateProjectRelativePath(archivePath, false); err != nil {
		return "", "", fmt.Errorf("source archive path: %w", err)
	}
	return commitID, filepath.Join(projectDir, filepath.FromSlash(archivePath)), nil
}

func sourceArchiveAlreadyExists(archivePath string) (bool, error) {
	archiveInfo, archiveErr := os.Lstat(archivePath)
	checksumInfo, checksumErr := os.Lstat(archivePath + ".sha256")
	if archiveErr != nil && !errors.Is(archiveErr, os.ErrNotExist) {
		return false, fmt.Errorf("inspect source archive")
	}
	if checksumErr != nil && !errors.Is(checksumErr, os.ErrNotExist) {
		return false, fmt.Errorf("inspect source archive checksum")
	}
	archiveExists := archiveErr == nil
	checksumExists := checksumErr == nil
	if archiveExists != checksumExists {
		return false, fmt.Errorf("source archive and checksum sidecar are incomplete; refusing to overwrite the commit-addressed package")
	}
	if !archiveExists {
		return false, nil
	}
	if archiveInfo.Mode()&os.ModeSymlink != 0 || !archiveInfo.Mode().IsRegular() || checksumInfo.Mode()&os.ModeSymlink != 0 || !checksumInfo.Mode().IsRegular() {
		return false, fmt.Errorf("source archive and checksum sidecar must be regular non-symlink files")
	}
	return true, nil
}

func importSourceArchive(ctx context.Context, projectDir string, spec ArtifactSpec, archivePath, commitID string) error {
	if err := validateProjectRelativePath(spec.Path, false); err != nil {
		return fmt.Errorf("source archive artifact path: %w", err)
	}
	archiveData, err := readVerifiedSourceArchive(archivePath)
	if err != nil {
		return err
	}

	projectRoot, err := filepath.EvalSymlinks(projectDir)
	if err != nil {
		return fmt.Errorf("resolve project root for source archive")
	}
	destination := filepath.Join(projectRoot, filepath.FromSlash(spec.Path))
	parent := filepath.Dir(destination)
	if err := os.MkdirAll(parent, 0o755); err != nil {
		return fmt.Errorf("create source archive staging parent")
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fmt.Errorf("resolve source archive staging parent")
	}
	if !sameCleanPath(parent, resolvedParent) {
		return fmt.Errorf("source archive artifact path must not traverse symbolic links")
	}
	if relative, err := filepath.Rel(projectRoot, resolvedParent); err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("source archive artifact path escapes project directory")
	}
	if relative, err := filepath.Rel(projectRoot, destination); err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("source archive artifact path escapes project directory")
	}

	staging, err := os.MkdirTemp(parent, ".ops-source-archive-")
	if err != nil {
		return fmt.Errorf("create source archive staging directory")
	}
	defer os.RemoveAll(staging)
	if err := extractSourceArchive(ctx, archiveData, staging); err != nil {
		return err
	}
	if err := verifyImportedRelease(staging, commitID); err != nil {
		return err
	}
	if err := applyExecutableFileModes(staging, spec.ExecutableFiles); err != nil {
		return err
	}

	destinationInfo, destinationErr := os.Lstat(destination)
	if destinationErr != nil && !errors.Is(destinationErr, os.ErrNotExist) {
		return fmt.Errorf("inspect existing source archive artifact directory")
	}
	if destinationErr == nil && (destinationInfo.Mode()&os.ModeSymlink != 0 || !destinationInfo.IsDir()) {
		return fmt.Errorf("source archive artifact path must be a directory and not a symbolic link")
	}
	if destinationErr == nil {
		backup, err := os.MkdirTemp(parent, ".ops-source-archive-backup-")
		if err != nil {
			return fmt.Errorf("prepare previous artifact backup")
		}
		if err := os.Remove(backup); err != nil {
			return fmt.Errorf("prepare previous artifact backup")
		}
		if err := os.Rename(destination, backup); err != nil {
			return fmt.Errorf("move previous artifact aside: %w", err)
		}
		if err := os.Rename(staging, destination); err != nil {
			if restoreErr := os.Rename(backup, destination); restoreErr != nil {
				return fmt.Errorf("activate imported artifact failed and previous artifact restoration failed: %v; %w", restoreErr, err)
			}
			return fmt.Errorf("activate imported source archive: %w", err)
		}
		if err := os.RemoveAll(backup); err != nil {
			return fmt.Errorf("remove previous artifact backup: %w", err)
		}
		return nil
	}
	if err := os.Rename(staging, destination); err != nil {
		return fmt.Errorf("activate imported source archive: %w", err)
	}
	return nil
}

func readVerifiedSourceArchive(archivePath string) ([]byte, error) {
	archiveData, err := readSafeRegularFile(archivePath, maxDeploymentArtifactBytes)
	if err != nil {
		return nil, fmt.Errorf("read source archive: %w", err)
	}
	checksumData, err := readSafeRegularFile(archivePath+".sha256", 4096)
	if err != nil {
		return nil, fmt.Errorf("read source archive checksum sidecar: %w", err)
	}
	fields := strings.Fields(string(checksumData))
	if len(fields) != 2 || len(fields[0]) != sha256.Size*2 || fields[1] != filepath.Base(archivePath) {
		return nil, fmt.Errorf("source archive checksum sidecar has an invalid format")
	}
	if _, err := hex.DecodeString(fields[0]); err != nil {
		return nil, fmt.Errorf("source archive checksum sidecar has an invalid SHA-256 digest")
	}
	digest := sha256.Sum256(archiveData)
	if !strings.EqualFold(fields[0], hex.EncodeToString(digest[:])) {
		return nil, fmt.Errorf("source archive does not match its checksum sidecar")
	}
	return archiveData, nil
}

func readSafeRegularFile(filePath string, maximum int64) ([]byte, error) {
	info, err := os.Lstat(filePath)
	if err != nil {
		return nil, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() || info.Size() < 0 || info.Size() > maximum {
		return nil, fmt.Errorf("file must be a regular non-symlink file within the size limit")
	}
	file, err := os.Open(filePath)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	openedInfo, err := file.Stat()
	if err != nil || !openedInfo.Mode().IsRegular() || !os.SameFile(info, openedInfo) || openedInfo.Size() != info.Size() {
		return nil, fmt.Errorf("file changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, maximum+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maximum || int64(len(data)) != openedInfo.Size() {
		return nil, fmt.Errorf("file changed or exceeds the size limit")
	}
	return data, nil
}

func extractSourceArchive(ctx context.Context, archiveData []byte, destination string) error {
	gzipReader, err := gzip.NewReader(bytes.NewReader(archiveData))
	if err != nil {
		return fmt.Errorf("open source archive gzip stream: %w", err)
	}
	defer gzipReader.Close()
	reader := tar.NewReader(gzipReader)
	seen := make(map[string]struct{})
	var unpackedBytes int64
	entries := 0
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read source archive entry: %w", err)
		}
		name, err := normalizeTarEntryPath(header.Name, header.Typeflag)
		if err != nil {
			return fmt.Errorf("source archive contains an unsafe path")
		}
		if _, exists := seen[name]; exists {
			return fmt.Errorf("source archive contains a duplicate path %q", name)
		}
		seen[name] = struct{}{}
		entries++
		if entries > maxDeploymentArtifactFiles {
			return fmt.Errorf("source archive contains too many entries")
		}
		if name == "." {
			if header.Typeflag != tar.TypeDir {
				return fmt.Errorf("source archive root entry must be a directory")
			}
			continue
		}
		if header.Size < 0 {
			return fmt.Errorf("source archive contains an invalid file size")
		}
		target := filepath.Join(destination, filepath.FromSlash(name))
		if relative, err := filepath.Rel(destination, target); err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			return fmt.Errorf("source archive entry escapes staging directory")
		}
		switch header.Typeflag {
		case tar.TypeDir:
			if header.Size != 0 {
				return fmt.Errorf("source archive directory entry has an invalid size")
			}
			if err := os.MkdirAll(target, 0o700); err != nil {
				return fmt.Errorf("create imported directory")
			}
		case tar.TypeReg, tar.TypeRegA:
			if header.Size > maxDeploymentArtifactBytes-unpackedBytes {
				return fmt.Errorf("source archive exceeds the deployment size limit")
			}
			unpackedBytes += header.Size
			if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
				return fmt.Errorf("create imported file parent")
			}
			file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err != nil {
				return fmt.Errorf("create imported file: %w", err)
			}
			written, copyErr := io.CopyN(file, reader, header.Size)
			closeErr := file.Close()
			if copyErr != nil || closeErr != nil || written != header.Size {
				return fmt.Errorf("write imported file")
			}
		default:
			return fmt.Errorf("source archive contains an unsupported entry type")
		}
	}
	if err := gzipReader.Close(); err != nil {
		return fmt.Errorf("finish source archive gzip stream: %w", err)
	}
	return nil
}

func normalizeTarPath(value string) (string, error) {
	if value == "" || strings.Contains(value, "\\") || hasControlCharacters(value) || path.IsAbs(value) {
		return "", fmt.Errorf("invalid archive path")
	}
	value = strings.TrimPrefix(value, "./")
	if value == "" {
		return ".", nil
	}
	clean := path.Clean(value)
	if clean != value || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", fmt.Errorf("archive path escapes the package root")
	}
	return clean, nil
}

func normalizeTarEntryPath(value string, typeflag byte) (string, error) {
	if typeflag == tar.TypeDir && strings.HasSuffix(value, "/") {
		value = strings.TrimSuffix(value, "/")
	}
	return normalizeTarPath(value)
}

func verifyImportedRelease(root, commitID string) error {
	if !gitCommitPattern.MatchString(commitID) {
		return fmt.Errorf("expected source release identifier is invalid")
	}
	releaseID, err := readSafeRegularFile(filepath.Join(root, "release-id"), 128)
	if err != nil {
		return fmt.Errorf("read imported release ID")
	}
	if strings.TrimSpace(string(releaseID)) != commitID {
		return fmt.Errorf("source archive release ID does not match Git HEAD")
	}

	checksumData, err := readSafeRegularFile(filepath.Join(root, "SHA256SUMS"), 4<<20)
	if err != nil {
		return fmt.Errorf("read imported inner checksum manifest")
	}
	checksums := make(map[string]string)
	scanner := bufio.NewScanner(bytes.NewReader(checksumData))
	scanner.Buffer(make([]byte, 1024), 1<<20)
	for scanner.Scan() {
		fields := strings.SplitN(scanner.Text(), "  ", 2)
		if len(fields) != 2 || len(fields[0]) != sha256.Size*2 {
			return fmt.Errorf("source archive inner checksum manifest has an invalid line")
		}
		if _, err := hex.DecodeString(fields[0]); err != nil {
			return fmt.Errorf("source archive inner checksum manifest has an invalid digest")
		}
		name, err := normalizeTarPath(fields[1])
		if err != nil || name == "." || name == "SHA256SUMS" {
			return fmt.Errorf("source archive inner checksum manifest has an unsafe path")
		}
		if _, exists := checksums[name]; exists {
			return fmt.Errorf("source archive inner checksum manifest has a duplicate path")
		}
		checksums[name] = strings.ToLower(fields[0])
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read source archive inner checksum manifest: %w", err)
	}
	if len(checksums) == 0 {
		return fmt.Errorf("source archive inner checksum manifest is empty")
	}

	seenFiles := make(map[string]struct{}, len(checksums))
	if err := filepath.WalkDir(root, func(filePath string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() {
			return nil
		}
		if entry.Type()&os.ModeSymlink != 0 || !entry.Type().IsRegular() {
			return fmt.Errorf("imported package contains an unsupported file type")
		}
		relative, err := filepath.Rel(root, filePath)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if name == "SHA256SUMS" {
			return nil
		}
		expected, exists := checksums[name]
		if !exists {
			return fmt.Errorf("source archive inner checksum manifest omits %q", name)
		}
		data, err := readSafeRegularFile(filePath, maxDeploymentArtifactBytes)
		if err != nil {
			return err
		}
		digest := sha256.Sum256(data)
		if expected != hex.EncodeToString(digest[:]) {
			return fmt.Errorf("source archive inner checksum does not match %q", name)
		}
		seenFiles[name] = struct{}{}
		return nil
	}); err != nil {
		return fmt.Errorf("verify imported source archive: %w", err)
	}
	if len(seenFiles) != len(checksums) {
		return fmt.Errorf("source archive inner checksum manifest references missing files")
	}
	return nil
}

func applyExecutableFileModes(root string, executableFiles []string) error {
	for _, executable := range executableFiles {
		if err := validateProjectRelativePath(executable, false); err != nil {
			return fmt.Errorf("invalid executable path in source archive: %w", err)
		}
		target := filepath.Join(root, filepath.FromSlash(executable))
		info, err := os.Lstat(target)
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return fmt.Errorf("declared executable source archive file is missing or not regular")
		}
		if err := os.Chmod(target, 0o700); err != nil {
			return fmt.Errorf("set executable mode on imported file")
		}
	}
	return nil
}

func sameCleanPath(first, second string) bool {
	firstAbs, firstErr := filepath.Abs(first)
	secondAbs, secondErr := filepath.Abs(second)
	return firstErr == nil && secondErr == nil && filepath.Clean(firstAbs) == filepath.Clean(secondAbs)
}
