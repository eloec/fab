package pipeline

import (
	"context"
	"encoding/csv"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// FileSource ingests a local CSV or JSON file. It implements the same
// ingestion contract as the s3 source (elo_pipelines.md §4 — "S3 file
// ingestion (CSV, JSON)") against the local filesystem, which makes it the
// dev stand-in when the s3 provider adapter is not installed.
type FileSource struct {
	Path string
}

// Fetch implements Source. The format is chosen by extension: .csv (header
// row defines the columns, values are strings) or .json (array of objects or
// a single object).
func (s FileSource) Fetch(_ context.Context) ([]map[string]any, error) {
	switch strings.ToLower(filepath.Ext(s.Path)) {
	case ".csv":
		return s.fetchCSV()
	case ".json":
		return s.fetchJSON()
	default:
		return nil, fmt.Errorf("file source: unsupported extension %q (want .csv or .json)", filepath.Ext(s.Path))
	}
}

func (s FileSource) fetchCSV() ([]map[string]any, error) {
	f, err := os.Open(s.Path)
	if err != nil {
		return nil, fmt.Errorf("file source: %w", err)
	}
	defer f.Close()
	records, err := csv.NewReader(f).ReadAll()
	if err != nil {
		return nil, fmt.Errorf("file source: parse %s: %w", s.Path, err)
	}
	if len(records) == 0 {
		return nil, nil
	}
	header := records[0]
	rows := make([]map[string]any, 0, len(records)-1)
	for _, rec := range records[1:] {
		row := make(map[string]any, len(header))
		for i, col := range header {
			if i < len(rec) {
				row[col] = rec[i]
			}
		}
		rows = append(rows, row)
	}
	return rows, nil
}

func (s FileSource) fetchJSON() ([]map[string]any, error) {
	b, err := os.ReadFile(s.Path)
	if err != nil {
		return nil, fmt.Errorf("file source: %w", err)
	}
	rows, err := decodeWebhookBody(b) // same shape rules: object or array of objects
	if err != nil {
		return nil, fmt.Errorf("file source: parse %s: %w", s.Path, err)
	}
	return rows, nil
}

func newFileSource(cfg SourceConfig) (Source, error) {
	path := cfg.setting("path", cfg.Source.Connection)
	if path == "" {
		return nil, fmt.Errorf("pipeline: file source needs a path (settings.path or source.connection)")
	}
	if !filepath.IsAbs(path) && cfg.BaseDir != "" {
		path = filepath.Join(cfg.BaseDir, path)
	}
	return FileSource{Path: path}, nil
}
