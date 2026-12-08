package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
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

func WriteSources(root, registryKey, accessProfile, crawlID string, sources []RecoveredSource) (string, error) {
	if len(sources) == 0 {
		return "", nil
	}
	if strings.TrimSpace(root) == "" || registryKey == "" || accessProfile == "" || crawlID == "" {
		return "", fmt.Errorf("archive root, registry key, access profile, and crawl ID are required")
	}
	return writeSourcesAt(root, filepath.Join("sources", safeSegment(registryKey), safeSegment(accessProfile), safeSegment(crawlID)), sources)
}

func writeSourcesAt(root, relativeTarget string, sources []RecoveredSource) (string, error) {
	groups := make(map[string]map[string]*recoveredSourceGroup)
	for _, source := range sources {
		canonicalPath := canonicalSourcePath(source.Path)
		content := []byte(source.Content)
		digest := sha256.Sum256(content)
		digestHex := hex.EncodeToString(digest[:])
		if groups[canonicalPath] == nil {
			groups[canonicalPath] = make(map[string]*recoveredSourceGroup)
		}
		group := groups[canonicalPath][digestHex]
		if group == nil {
			group = &recoveredSourceGroup{
				path:          canonicalPath,
				originalPaths: make(map[string]struct{}),
				content:       content,
				digest:        digestHex,
				provenance:    make(map[SourceProvenance]struct{}),
			}
			groups[canonicalPath][digestHex] = group
		}
		group.originalPaths[source.Path] = struct{}{}
		group.provenance[SourceProvenance{
			SourceMapURL:  source.SourceMapURL,
			BundleURL:     source.BundleURL,
			BundleName:    source.BundleName,
			RegistryKey:   source.RegistryKey,
			AccessProfile: source.AccessProfile,
		}] = struct{}{}
	}

	rootPath, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve archive root: %w", err)
	}
	target := filepath.Join(rootPath, relativeTarget)
	parent := filepath.Dir(target)
	if err := os.MkdirAll(parent, 0755); err != nil {
		return "", fmt.Errorf("create recovered-source directory: %w", err)
	}
	if _, err := os.Lstat(target); err == nil {
		return "", fmt.Errorf("recovered-source tree already exists at %q", target)
	} else if !os.IsNotExist(err) {
		return "", fmt.Errorf("check recovered-source tree path: %w", err)
	}
	staging, err := os.MkdirTemp(parent, ".sources-pending-")
	if err != nil {
		return "", fmt.Errorf("stage recovered-source tree: %w", err)
	}
	defer os.RemoveAll(staging)

	paths := make([]string, 0, len(groups))
	for sourcePath := range groups {
		paths = append(paths, sourcePath)
	}
	sort.Strings(paths)
	metadata := make([]RecoveredSourceMetadata, 0)
	for _, sourcePath := range paths {
		versions := groups[sourcePath]
		digests := make([]string, 0, len(versions))
		for digest := range versions {
			digests = append(digests, digest)
		}
		sort.Strings(digests)
		for _, digest := range digests {
			group := versions[digest]
			relativePath := filepath.Join("files", filepath.FromSlash(sourcePath))
			if len(versions) > 1 {
				relativePath = filepath.Join(
					"conflicts",
					filepath.FromSlash(sourcePath),
					digest+".source",
				)
			}
			group.archivePath = filepath.ToSlash(filepath.Join(relativeTarget, relativePath))
			if err := writeSyncedFile(filepath.Join(staging, relativePath), group.content); err != nil {
				return "", fmt.Errorf("write recovered source %q: %w", sourcePath, err)
			}
			metadata = append(metadata, recoveredSourceMetadata(group))
		}
	}

	index, err := json.MarshalIndent(metadata, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode recovered-source metadata: %w", err)
	}
	index = append(index, '\n')
	if err := writeSyncedFile(filepath.Join(staging, "metadata.json"), index); err != nil {
		return "", fmt.Errorf("write recovered-source metadata: %w", err)
	}
	if err := os.Rename(staging, target); err != nil {
		return "", fmt.Errorf("publish recovered-source tree: %w", err)
	}
	return target, nil
}

func canonicalSourcePath(sourcePath string) string {
	normalized := path.Clean(strings.ReplaceAll(sourcePath, "\\", "/"))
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
		segments = append(segments, safeSegment(segment))
	}
	if len(segments) == 0 {
		digest := sha256.Sum256([]byte(sourcePath))
		return "unnamed-" + hex.EncodeToString(digest[:8])
	}
	return filepath.ToSlash(filepath.Join(segments...))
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
