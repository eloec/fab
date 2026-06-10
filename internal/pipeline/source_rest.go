package pipeline

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// RESTSource is the paginated rest-api source from elo_pipelines.md §4.
//
// It GETs BaseURL+Path repeatedly, advancing PageParam from 1, until a page
// comes back empty (or shorter than PageSize). Responses may be a bare JSON
// array or an object wrapping the array under ItemsField ("items" by default).
type RESTSource struct {
	Client        *http.Client
	BaseURL       string
	Path          string
	PageParam     string // empty → single unpaginated request
	PageSizeParam string
	PageSize      int
	ItemsField    string
}

// maxRESTPages bounds runaway pagination against misbehaving APIs.
const maxRESTPages = 10000

// Fetch implements Source.
func (s RESTSource) Fetch(ctx context.Context) ([]map[string]any, error) {
	client := s.Client
	if client == nil {
		client = http.DefaultClient
	}
	var out []map[string]any
	for page := 1; page <= maxRESTPages; page++ {
		u, err := s.pageURL(page)
		if err != nil {
			return nil, err
		}
		items, err := s.fetchPage(ctx, client, u)
		if err != nil {
			return nil, err
		}
		out = append(out, items...)
		if s.PageParam == "" || len(items) == 0 || (s.PageSize > 0 && len(items) < s.PageSize) {
			return out, nil
		}
	}
	return nil, fmt.Errorf("rest-api source: pagination exceeded %d pages — check page_param %q", maxRESTPages, s.PageParam)
}

func (s RESTSource) pageURL(page int) (string, error) {
	base := strings.TrimSuffix(s.BaseURL, "/")
	path := s.Path
	if path != "" && !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	u, err := url.Parse(base + path)
	if err != nil {
		return "", fmt.Errorf("rest-api source: bad URL: %w", err)
	}
	q := u.Query()
	if s.PageParam != "" {
		q.Set(s.PageParam, strconv.Itoa(page))
		if s.PageSizeParam != "" && s.PageSize > 0 {
			q.Set(s.PageSizeParam, strconv.Itoa(s.PageSize))
		}
	}
	u.RawQuery = q.Encode()
	return u.String(), nil
}

func (s RESTSource) fetchPage(ctx context.Context, client *http.Client, u string) ([]map[string]any, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("rest-api source: GET %s: %w", u, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("rest-api source: GET %s: status %d", u, resp.StatusCode)
	}
	return decodeRows(body, s.itemsField())
}

func (s RESTSource) itemsField() string {
	if s.ItemsField != "" {
		return s.ItemsField
	}
	return "items"
}

// decodeRows parses body as a JSON array of objects, or as an object holding
// the array under itemsField.
func decodeRows(body []byte, itemsField string) ([]map[string]any, error) {
	var rows []map[string]any
	if err := json.Unmarshal(body, &rows); err == nil {
		return rows, nil
	}
	var wrapper map[string]json.RawMessage
	if err := json.Unmarshal(body, &wrapper); err != nil {
		return nil, fmt.Errorf("response is neither a JSON array nor an object: %w", err)
	}
	raw, ok := wrapper[itemsField]
	if !ok {
		return nil, fmt.Errorf("response object has no %q field", itemsField)
	}
	if err := json.Unmarshal(raw, &rows); err != nil {
		return nil, fmt.Errorf("field %q is not an array of objects: %w", itemsField, err)
	}
	return rows, nil
}

func newRESTSource(cfg SourceConfig) (Source, error) {
	baseURL := cfg.setting("base_url", cfg.Source.Connection)
	if baseURL == "" {
		return nil, fmt.Errorf("pipeline: rest-api source needs a base URL (settings.base_url or source.connection)")
	}
	return RESTSource{
		Client:        cfg.HTTP,
		BaseURL:       baseURL,
		Path:          cfg.setting("path", ""),
		PageParam:     cfg.setting("page_param", ""),
		PageSizeParam: cfg.setting("page_size_param", ""),
		PageSize:      cfg.settingInt("page_size", 0),
		ItemsField:    cfg.setting("items_field", ""),
	}, nil
}
