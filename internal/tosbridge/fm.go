package tosbridge

import (
	"encoding/json"
	"fmt"
	"net/url"

	"strings"
)

// FMEntry is one row of a TOS file-manager directory listing.
type FMEntry struct {
	Name   string
	Path   string
	Size   int64
	MTime  int64 // unix seconds
	IsDir  bool
	Hidden bool
}

// FMList lists one directory AS the session user via the file manager API.
// Paginates through the whole directory (limit per page).
func (c *Client) FMList(dir string, limit int) ([]FMEntry, error) {
	var out []FMEntry
	for start := 0; ; start += limit {
		path := fmt.Sprintf("/v2/fileManage/list?path=%s&start=%d&limit=%d",
			url.QueryEscape(dir), start, limit)
		raw, err := c.Get(path)
		if err != nil {
			return nil, err
		}
		var envelope struct {
			Code bool   `json:"code"`
			Msg  string `json:"msg"`
			Data struct {
				Total int `json:"total"`
				Data  []struct {
					Name       string `json:"name"`
					Path       string `json:"path"`
					FType      string `json:"f_type"`
					Size       int64  `json:"size"`
					MTimeStamp int64  `json:"m_time_stamp"`
					Hidden     bool   `json:"hidden"`
				} `json:"data"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &envelope); err != nil {
			return nil, fmt.Errorf("unexpected TOS list reply: %w", err)
		}
		if !envelope.Code {
			return nil, fmt.Errorf("TOS refused list: %s", envelope.Msg)
		}
		for _, f := range envelope.Data.Data {
			out = append(out, FMEntry{
				Name:   f.Name,
				Path:   f.Path,
				Size:   f.Size,
				MTime:  f.MTimeStamp,
				IsDir:  f.FType == "folder",
				Hidden: f.Hidden,
			})
		}
		if len(envelope.Data.Data) == 0 || start+limit >= envelope.Data.Total {
			break
		}
	}
	return out, nil
}

// FMRead reads one file AS the session user via the file manager download
// endpoint, capped at maxBytes.
func (c *Client) FMRead(path string, maxBytes int64) ([]byte, error) {
	req := mustRequest("GET", c.url("/v2/fileManage/fileDownload?paths="+url.QueryEscape(path)), nil)
	resp, raw, err := c.do(req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("fileDownload %s: HTTP %d", path, resp.StatusCode)
	}
	// error replies arrive as JSON envelopes; real content starts elsewhere
	trimmed := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trimmed, "{") && strings.Contains(trimmed, "\"code\":false") {
		return nil, fmt.Errorf("TOS refused file read: %.160s", trimmed)
	}
	if int64(len(raw)) > maxBytes {
		return raw[:maxBytes], nil
	}
	return raw, nil
}
