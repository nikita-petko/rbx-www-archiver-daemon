package archive

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
)

type RecoveredSource struct {
	Path          string
	Content       string
	SourceMapURL  string
	BundleURL     string
	BundleName    string
	RegistryKey   string
	AccessProfile string
}

type SourceLayoutMode string

const (
	SourceLayoutDefault     SourceLayoutMode = "default"
	SourceLayoutSourcesOnly SourceLayoutMode = "sources-only"
)

func (mode SourceLayoutMode) Validate() error {
	if mode != "" && mode != SourceLayoutDefault && mode != SourceLayoutSourcesOnly {
		return fmt.Errorf("invalid source layout %q: expected default or sources-only", mode)
	}
	return nil
}

type SourceProvenance struct {
	SourceMapURL  string `json:"source_map_url"`
	BundleURL     string `json:"bundle_url"`
	BundleName    string `json:"bundle_name"`
	RegistryKey   string `json:"registry_key,omitempty"`
	AccessProfile string `json:"access_profile,omitempty"`
}

type RecoveredSourceMetadata struct {
	SourcePath    string             `json:"source_path"`
	OriginalPaths []string           `json:"original_paths"`
	SHA256        string             `json:"sha256"`
	ArchivePath   string             `json:"archive_path"`
	Provenance    []SourceProvenance `json:"provenance"`
}

type recoveredSourceGroup struct {
	path          string
	originalPaths map[string]struct{}
	content       []byte
	digest        string
	provenance    map[SourceProvenance]struct{}
	archivePath   string
}

type recoveredSourceFile struct {
	path  string
	group *recoveredSourceGroup
}

func WriteSources(root, registryKey, accessProfile, crawlID string, sources []RecoveredSource) (string, error) {
	if len(sources) == 0 {
		return "", nil
	}
	if strings.TrimSpace(root) == "" || registryKey == "" || accessProfile == "" || crawlID == "" {
		return "", fmt.Errorf("archive root, registry key, access profile, and crawl ID are required")
	}
	return writeSourcesAt(root, filepath.Join("sources", safeSegment(registryKey), safeSegment(accessProfile), safeSegment(crawlID)), sources, SourceLayoutDefault)
}

func writeSourcesAt(root, relativeTarget string, sources []RecoveredSource, mode SourceLayoutMode) (string, error) {
	target, _, err := writeSourcesAtReusing(root, relativeTarget, sources, mode, "")
	return target, err
}

func writeSourcesAtReusing(root, relativeTarget string, sources []RecoveredSource, mode SourceLayoutMode, existing string) (string, bool, error) {
	if err := mode.Validate(); err != nil {
		return "", false, err
	}
	groups := make(map[string]map[string]*recoveredSourceGroup)
	for _, source := range sources {
		canonicalPath := canonicalSourcePath(source.Path)
		if groups[canonicalPath] == nil {
			groups[canonicalPath] = make(map[string]*recoveredSourceGroup)
		}
		group := groups[canonicalPath][source.Content]
		if group == nil {
			content := []byte(source.Content)
			digest := sha256.Sum256(content)
			group = &recoveredSourceGroup{
				path:    canonicalPath,
				content: content,
				digest:  hex.EncodeToString(digest[:]),
			}
			if mode != SourceLayoutSourcesOnly {
				group.originalPaths = make(map[string]struct{})
				group.provenance = make(map[SourceProvenance]struct{})
			}
			groups[canonicalPath][source.Content] = group
		}
		if mode != SourceLayoutSourcesOnly {
			group.originalPaths[source.Path] = struct{}{}
			group.provenance[SourceProvenance{
				SourceMapURL:  source.SourceMapURL,
				BundleURL:     source.BundleURL,
				BundleName:    source.BundleName,
				RegistryKey:   source.RegistryKey,
				AccessProfile: source.AccessProfile,
			}] = struct{}{}
		}
	}

	rootPath, err := filepath.Abs(root)
	if err != nil {
		return "", false, fmt.Errorf("resolve archive root: %w", err)
	}
	target := filepath.Join(rootPath, relativeTarget)
	if _, err := os.Lstat(target); err == nil {
		return "", false, fmt.Errorf("recovered-source tree already exists at %q", target)
	} else if !os.IsNotExist(err) {
		return "", false, fmt.Errorf("check recovered-source tree path: %w", err)
	}

	paths := make([]string, 0, len(groups))
	for sourcePath := range groups {
		paths = append(paths, sourcePath)
	}
	sort.Strings(paths)
	reserved := make(map[string]bool, len(paths))
	directories := make(map[string]bool)
	if mode == SourceLayoutSourcesOnly {
		for _, sourcePath := range paths {
			reserved[sourcePath] = true
			for parent := path.Dir(sourcePath); parent != "."; parent = path.Dir(parent) {
				directories[parent] = true
			}
		}
	}
	metadata := make([]RecoveredSourceMetadata, 0)
	var files []recoveredSourceFile
	for _, sourcePath := range paths {
		versions := groups[sourcePath]
		orderedVersions := make([]*recoveredSourceGroup, 0, len(versions))
		for _, group := range versions {
			orderedVersions = append(orderedVersions, group)
		}
		sort.Slice(orderedVersions, func(left, right int) bool {
			if orderedVersions[left].digest != orderedVersions[right].digest {
				return orderedVersions[left].digest < orderedVersions[right].digest
			}
			return bytes.Compare(orderedVersions[left].content, orderedVersions[right].content) < 0
		})
		for index, group := range orderedVersions {
			digest := group.digest
			relativePath := filepath.Join("files", filepath.FromSlash(sourcePath))
			if mode == SourceLayoutSourcesOnly {
				name := sourcePath
				if index != 0 || directories[name] {
					name = sourceConflictPath(sourcePath, digest, reserved, directories)
				}
				reserved[name] = true
				relativePath = filepath.FromSlash(name)
			} else if len(versions) > 1 {
				relativePath = filepath.Join(
					"conflicts",
					filepath.FromSlash(sourcePath),
					digest+".source",
				)
			}
			group.archivePath = filepath.ToSlash(filepath.Join(relativeTarget, relativePath))
			files = append(files, recoveredSourceFile{path: relativePath, group: group})
			if mode != SourceLayoutSourcesOnly {
				metadata = append(metadata, recoveredSourceMetadata(group))
			}
		}
	}

	if existing != "" && mode == SourceLayoutSourcesOnly {
		info, err := os.Lstat(existing)
		if err != nil && !os.IsNotExist(err) {
			return "", false, fmt.Errorf("check existing source tree: %w", err)
		}
		if err == nil && info.IsDir() {
			digests, err := sourceFileDigests(context.Background(), existing, mode)
			if err != nil {
				return "", false, fmt.Errorf("compare existing source tree: %w", err)
			}
			same := len(digests) == len(files)
			for _, file := range files {
				digest, ok := digests[filepath.ToSlash(file.path)]
				if !ok || hex.EncodeToString(digest[:]) != file.group.digest {
					same = false
					break
				}
			}
			if same {
				return existing, true, nil
			}
		}
	}

	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", false, fmt.Errorf("create recovered-source directory: %w", err)
	}
	staging, err := os.MkdirTemp(parent, ".sources-pending-")
	if err != nil {
		return "", false, fmt.Errorf("stage recovered-source tree: %w", err)
	}
	defer os.RemoveAll(staging)
	outputDirectories := make(map[string]struct{})
	for _, file := range files {
		for directory := filepath.Dir(file.path); directory != "."; directory = filepath.Dir(directory) {
			outputDirectories[directory] = struct{}{}
		}
	}
	orderedDirectories := make([]string, 0, len(outputDirectories))
	for directory := range outputDirectories {
		orderedDirectories = append(orderedDirectories, directory)
	}
	sort.Strings(orderedDirectories)
	for _, directory := range orderedDirectories {
		if err := os.MkdirAll(filepath.Join(staging, directory), 0755); err != nil {
			return "", false, fmt.Errorf("create recovered-source directory %q: %w", directory, err)
		}
	}
	if err := writeRecoveredSourceFiles(staging, files); err != nil {
		return "", false, err
	}
	if mode != SourceLayoutSourcesOnly {
		index, err := json.MarshalIndent(metadata, "", "  ")
		if err != nil {
			return "", false, fmt.Errorf("encode recovered-source metadata: %w", err)
		}
		index = append(index, '\n')
		if err := writeStagedFile(filepath.Join(staging, "metadata.json"), index); err != nil {
			return "", false, fmt.Errorf("write recovered-source metadata: %w", err)
		}
	}
	if err := os.Rename(staging, target); err != nil {
		return "", false, fmt.Errorf("publish recovered-source tree: %w", err)
	}
	return target, false, nil
}

func writeRecoveredSourceFiles(staging string, files []recoveredSourceFile) error {
	if len(files) == 0 {
		return nil
	}
	type writeJob struct {
		index int
		file  recoveredSourceFile
	}
	jobs := make(chan writeJob)
	errs := make([]error, len(files))
	workerCount := min(4, runtime.GOMAXPROCS(0), len(files))
	var workers sync.WaitGroup
	workers.Add(workerCount)
	for range workerCount {
		go func() {
			defer workers.Done()
			for job := range jobs {
				if err := writeStagedFileInExistingDir(filepath.Join(staging, job.file.path), job.file.group.content); err != nil {
					errs[job.index] = err
				}
			}
		}()
	}
	for index, file := range files {
		jobs <- writeJob{index: index, file: file}
	}
	close(jobs)
	workers.Wait()
	for index, err := range errs {
		if err != nil {
			return fmt.Errorf("write recovered source %q: %w", files[index].group.path, err)
		}
	}
	return nil
}

func sourceConflictPath(sourcePath, digest string, reserved, directories map[string]bool) string {
	extension := path.Ext(sourcePath)
	stem := strings.TrimSuffix(sourcePath, extension)
	if stem == "" || strings.HasSuffix(stem, "/") {
		stem, extension = sourcePath, ""
	}
	for length := 8; length <= len(digest); length += 4 {
		candidate := stem + "." + digest[:length] + extension
		if !reserved[candidate] && !directories[candidate] {
			return candidate
		}
	}
	for suffix := 1; ; suffix++ {
		candidate := fmt.Sprintf("%s.%s.%d%s", stem, digest, suffix, extension)
		if !reserved[candidate] && !directories[candidate] {
			return candidate
		}
	}
}

func canonicalSourcePath(sourcePath string) string {
	normalized := strings.ReplaceAll(sourcePath, "\\", "/")
	if len(normalized) >= len("webpack://") && strings.EqualFold(normalized[:len("webpack://")], "webpack://") {
		normalized = normalized[len("webpack://"):]
	}
	normalized = path.Clean(normalized)
	if normalized == "." || normalized == "/" {
		digest := sha256.Sum256([]byte(sourcePath))
		return "unnamed-" + hex.EncodeToString(digest[:8])
	}
	normalized = strings.TrimPrefix(normalized, "/")
	var segments []string
	for _, segment := range strings.Split(normalized, "/") {
		if segment == "" || segment == "." || segment == ".." {
			continue
		}
		segments = append(segments, safeSourceSegment(segment))
	}
	if len(segments) == 0 {
		digest := sha256.Sum256([]byte(sourcePath))
		return "unnamed-" + hex.EncodeToString(digest[:8])
	}
	return filepath.ToSlash(filepath.Join(segments...))
}

func safeSourceSegment(segment string) string {
	if len(segment) <= 180 && !strings.HasSuffix(segment, ".") &&
		!strings.HasPrefix(strings.ToLower(segment), ".git") {
		safe := true
		for _, character := range segment {
			if (character < 'a' || character > 'z') &&
				(character < 'A' || character > 'Z') &&
				(character < '0' || character > '9') &&
				!strings.ContainsRune("._-@+=$", character) {
				safe = false
				break
			}
		}
		if safe {
			return segment
		}
	}
	return safeSegment(segment)
}

func recoveredSourceMetadata(group *recoveredSourceGroup) RecoveredSourceMetadata {
	originalPaths := make([]string, 0, len(group.originalPaths))
	for originalPath := range group.originalPaths {
		originalPaths = append(originalPaths, originalPath)
	}
	sort.Strings(originalPaths)
	provenance := make([]SourceProvenance, 0, len(group.provenance))
	for item := range group.provenance {
		provenance = append(provenance, item)
	}
	sort.Slice(provenance, func(left, right int) bool {
		if provenance[left].SourceMapURL != provenance[right].SourceMapURL {
			return provenance[left].SourceMapURL < provenance[right].SourceMapURL
		}
		if provenance[left].BundleURL != provenance[right].BundleURL {
			return provenance[left].BundleURL < provenance[right].BundleURL
		}
		if provenance[left].BundleName != provenance[right].BundleName {
			return provenance[left].BundleName < provenance[right].BundleName
		}
		if provenance[left].RegistryKey != provenance[right].RegistryKey {
			return provenance[left].RegistryKey < provenance[right].RegistryKey
		}
		return provenance[left].AccessProfile < provenance[right].AccessProfile
	})
	return RecoveredSourceMetadata{
		SourcePath:    group.path,
		OriginalPaths: originalPaths,
		SHA256:        group.digest,
		ArchivePath:   group.archivePath,
		Provenance:    provenance,
	}
}
