package archive

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func sourceContributionPath(root, key, profile string) string {
	return filepath.Join(root, "state", "source-contributions", safeSegment(key), safeSegment(profile)+".json")
}

type sourceContribution struct {
	CrawlID       string            `json:"crawl_id"`
	RegistryKey   string            `json:"registry_key"`
	AccessProfile string            `json:"access_profile"`
	Sources       []RecoveredSource `json:"sources"`
}

// combinedSources reconstructs the latest successful contribution of every
// page, replacing only the contribution for the page currently being saved.
func combinedSources(root string, current PageMetadata, sources []RecoveredSource) ([]RecoveredSource, error) {
	combined := make([]RecoveredSource, 0, len(sources))
	for _, source := range sources {
		source.RegistryKey = current.RegistryKey
		source.AccessProfile = current.AccessProfile
		combined = append(combined, source)
	}
	states := filepath.Join(root, "state", "pages")
	err := filepath.WalkDir(states, func(path string, entry os.DirEntry, walkErr error) error {
		if os.IsNotExist(walkErr) && path == states {
			return nil
		}
		if walkErr != nil {
			return walkErr
		}
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var state PageState
		if err := decodeStrictJSON(data, &state); err != nil {
			return fmt.Errorf("decode page state %q: %w", path, err)
		}
		validated, err := ReadPageState(root, state.RegistryKey, state.AccessProfile)
		if err != nil {
			return fmt.Errorf("read page state %q: %w", path, err)
		}
		if validated == nil {
			return fmt.Errorf("page state %q disappeared", path)
		}
		if state.RegistryKey == current.RegistryKey && state.AccessProfile == current.AccessProfile {
			return nil
		}
		contribution, err := os.ReadFile(sourceContributionPath(root, state.RegistryKey, state.AccessProfile))
		if os.IsNotExist(err) {
			legacy, err := readLegacySources(root, *validated)
			if err != nil {
				return fmt.Errorf("recover previous sources for %s/%s: %w", state.RegistryKey, state.AccessProfile, err)
			}
			combined = append(combined, legacy...)
			return nil
		}
		if err != nil {
			return err
		}
		var previous sourceContribution
		if err := decodeStrictJSON(contribution, &previous); err != nil {
			return fmt.Errorf("decode source contribution %q: %w", path, err)
		}
		if previous.CrawlID != state.LastSuccessfulCrawlID || previous.RegistryKey != state.RegistryKey || previous.AccessProfile != state.AccessProfile {
			return fmt.Errorf("source contribution for %s/%s does not match last successful page state", state.RegistryKey, state.AccessProfile)
		}
		for _, source := range previous.Sources {
			source.RegistryKey = state.RegistryKey
			source.AccessProfile = state.AccessProfile
			combined = append(combined, source)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("collect latest recovered sources: %w", err)
	}
	return combined, nil
}

func readLegacySources(root string, state PageState) ([]RecoveredSource, error) {
	identity := IdentityMisc
	if state.IdentityClassification != IdentityMisc {
		identity = safeSegment(state.ObservedInternalPageName)
	}
	metadataPath := filepath.Join(root, "pages", safeSegment(state.RegistryKey), safeSegment(state.AccessProfile), identity, safeSegment(state.LastSuccessfulCrawlID), "metadata.json")
	data, err := os.ReadFile(metadataPath)
	if err != nil {
		return nil, fmt.Errorf("read last successful snapshot: %w", err)
	}
	var page PageMetadata
	if err := json.Unmarshal(data, &page); err != nil {
		return nil, fmt.Errorf("decode last successful snapshot: %w", err)
	}
	if page.CrawlID != state.LastSuccessfulCrawlID || page.RegistryKey != state.RegistryKey || page.AccessProfile != state.AccessProfile {
		return nil, fmt.Errorf("last successful snapshot does not match page state")
	}
	if page.SourceTreePath == "" {
		if page.SourceTreeStatus != "empty" && page.SourceTreeStatus != "not_found" {
			return nil, fmt.Errorf("last successful snapshot has no source tree")
		}
		return nil, nil
	}
	indexPath, err := archivedSourcePath(root, filepath.ToSlash(filepath.Join(page.SourceTreePath, "metadata.json")))
	if err != nil {
		return nil, err
	}
	index, err := os.ReadFile(indexPath)
	if err != nil {
		return nil, err
	}
	var entries []RecoveredSourceMetadata
	if err := json.Unmarshal(index, &entries); err != nil {
		return nil, err
	}
	var sources []RecoveredSource
	for _, entry := range entries {
		contentPath, err := archivedSourcePath(root, entry.ArchivePath)
		if err != nil {
			return nil, err
		}
		content, err := os.ReadFile(contentPath)
		if err != nil {
			return nil, err
		}
		digest := sha256.Sum256(content)
		if hex.EncodeToString(digest[:]) != entry.SHA256 {
			return nil, fmt.Errorf("legacy recovered source digest mismatch")
		}
		if len(entry.OriginalPaths) == 0 || len(entry.Provenance) == 0 {
			return nil, fmt.Errorf("legacy recovered source lacks provenance")
		}
		for _, original := range entry.OriginalPaths {
			for _, provenance := range entry.Provenance {
				sources = append(sources, RecoveredSource{
					Path: original, Content: string(content), SourceMapURL: provenance.SourceMapURL,
					BundleURL: provenance.BundleURL, BundleName: provenance.BundleName,
					RegistryKey: state.RegistryKey, AccessProfile: state.AccessProfile,
				})
			}
		}
	}
	return sources, nil
}

func archivedSourcePath(root, relative string) (string, error) {
	if filepath.IsAbs(relative) || strings.Contains(relative, "\\") {
		return "", fmt.Errorf("invalid archived source path")
	}
	clean := filepath.Clean(filepath.FromSlash(relative))
	if !strings.HasPrefix(filepath.ToSlash(clean), "sources/") {
		return "", fmt.Errorf("archived source path is outside sources")
	}
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return "", err
	}
	target, err := filepath.EvalSymlinks(filepath.Join(root, clean))
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(filepath.Join(root, "sources"), target)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", fmt.Errorf("archived source path resolves outside archive")
	}
	return target, nil
}
