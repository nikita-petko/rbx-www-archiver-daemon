package archive

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type PageRunFailure struct {
	CrawlID       string    `json:"crawl_id"`
	RegistryKey   string    `json:"registry_key"`
	AccessProfile string    `json:"access_profile"`
	RequestedURL  string    `json:"requested_url,omitempty"`
	StartedAt     time.Time `json:"started_at"`
	FailedAt      time.Time `json:"failed_at"`
	Error         string    `json:"error"`
}

func WritePageRunFailure(root string, failure PageRunFailure) error {
	if strings.TrimSpace(root) == "" || failure.CrawlID == "" || failure.RegistryKey == "" ||
		failure.AccessProfile == "" || failure.Error == "" {
		return fmt.Errorf("archive root and page-run failure details are required")
	}
	rootPath, err := filepath.Abs(root)
	if err != nil {
		return fmt.Errorf("resolve archive root for page-run failure: %w", err)
	}
	if err := os.MkdirAll(rootPath, 0755); err != nil {
		return fmt.Errorf("create archive root for page-run failure: %w", err)
	}
	rootPath, err = filepath.EvalSymlinks(rootPath)
	if err != nil {
		return fmt.Errorf("resolve archive root symlinks for page-run failure: %w", err)
	}

	baseDirectory := filepath.Join(rootPath, "failures")
	repositoryRoot, repositoryErr := runGit(context.Background(), rootPath, "rev-parse", "--show-toplevel")
	if repositoryErr == nil {
		resolvedRepositoryRoot, resolveErr := filepath.EvalSymlinks(strings.TrimSpace(string(repositoryRoot)))
		if resolveErr != nil {
			return fmt.Errorf("resolve archive Git repository for page-run failure: %w", resolveErr)
		}
		if resolvedRepositoryRoot == rootPath {
			gitDirectory, gitErr := runGit(context.Background(), rootPath, "rev-parse", "--absolute-git-dir")
			if gitErr != nil {
				return fmt.Errorf("resolve archive Git metadata for page-run failure: %w", gitErr)
			}
			baseDirectory = filepath.Join(strings.TrimSpace(string(gitDirectory)), "archiver-run-failures")
		}
	}

	targetDirectory := filepath.Join(
		baseDirectory,
		safeSegment(failure.RegistryKey),
		safeSegment(failure.AccessProfile),
	)
	if err := os.MkdirAll(targetDirectory, 0755); err != nil {
		return fmt.Errorf("create page-run failure directory: %w", err)
	}
	encoded, err := json.MarshalIndent(failure, "", "  ")
	if err != nil {
		return fmt.Errorf("encode page-run failure: %w", err)
	}
	encoded = append(encoded, '\n')
	file, err := os.CreateTemp(targetDirectory, ".failure-")
	if err != nil {
		return fmt.Errorf("stage page-run failure: %w", err)
	}
	tempPath := file.Name()
	defer os.Remove(tempPath)
	if _, err := file.Write(encoded); err != nil {
		_ = file.Close()
		return fmt.Errorf("write page-run failure: %w", err)
	}
	if err := file.Sync(); err != nil {
		_ = file.Close()
		return fmt.Errorf("sync page-run failure: %w", err)
	}
	if err := file.Close(); err != nil {
		return fmt.Errorf("close page-run failure: %w", err)
	}
	target := filepath.Join(targetDirectory, safeSegment(failure.CrawlID)+".json")
	if _, err := os.Lstat(target); err == nil {
		return fmt.Errorf("page-run failure already exists at %q", target)
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("check page-run failure path: %w", err)
	}
	if err := os.Rename(tempPath, target); err != nil {
		return fmt.Errorf("publish page-run failure: %w", err)
	}
	return nil
}
