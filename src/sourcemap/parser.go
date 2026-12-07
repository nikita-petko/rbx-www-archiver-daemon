package sourcemap

import (
	"bytes"
	"encoding/json"
	"fmt"
)

type Source struct {
	Path    string
	Content string
}

type sourceMapDocument struct {
	Sources        []string           `json:"sources"`
	SourcesContent []*string          `json:"sourcesContent"`
	Sections       []sourceMapSection `json:"sections"`
}

type sourceMapSection struct {
	Map *sourceMapDocument `json:"map"`
}

func Parse(data []byte) ([]Source, error) {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil, fmt.Errorf("source map must be a JSON object")
	}

	var document sourceMapDocument
	if err := json.Unmarshal(data, &document); err != nil {
		return nil, fmt.Errorf("decode source map: %w", err)
	}

	sources := make([]Source, 0)
	if err := appendSources(&sources, &document); err != nil {
		return nil, err
	}

	return sources, nil
}

func appendSources(sources *[]Source, document *sourceMapDocument) error {
	if document == nil {
		return fmt.Errorf("source map section has no map")
	}

	for i, path := range document.Sources {
		if i >= len(document.SourcesContent) || document.SourcesContent[i] == nil {
			continue
		}
		*sources = append(*sources, Source{
			Path:    path,
			Content: *document.SourcesContent[i],
		})
	}

	for i, section := range document.Sections {
		if section.Map == nil {
			return fmt.Errorf("source map section %d has no embedded map", i)
		}
		if err := appendSources(sources, section.Map); err != nil {
			return fmt.Errorf("parse source map section %d: %w", i, err)
		}
	}

	return nil
}
