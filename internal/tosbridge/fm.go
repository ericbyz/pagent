package tosbridge

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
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

// FMPage reads exactly one page. Callers advance by the actual row count,
// since the appliance can cap the requested limit.
func (c *Client) FMPage(ctx context.Context, dir string, start, limit int) ([]FMEntry, int, error) {
	var out []FMEntry
	path := fmt.Sprintf("/v2/fileManage/list?path=%s&start=%d&limit=%d",
		url.QueryEscape(dir), start, limit)
	raw, err := c.getContext(ctx, path)
	if err != nil {
		return nil, 0, err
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
		return nil, 0, fmt.Errorf("unexpected TOS list reply: %w", err)
	}
	if !envelope.Code {
		return nil, 0, fmt.Errorf("TOS refused list: %s", envelope.Msg)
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
	if len(out) == 0 && start < envelope.Data.Total {
		return nil, 0, fmt.Errorf("incomplete TOS listing at offset %d", start)
	}
	return out, envelope.Data.Total, nil
}

// FMRead reads one file AS the session user via the file manager download
// endpoint, capped at maxBytes.
func (c *Client) FMRead(path string, maxBytes int64) ([]byte, error) {
	return c.FMReadContext(context.Background(), path, maxBytes)
}
func (c *Client) FMReadContext(ctx context.Context, path string, maxBytes int64) ([]byte, error) {
	body, err := c.OpenFile(ctx, path)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	raw, err := io.ReadAll(io.LimitReader(body, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > maxBytes {
		return nil, fmt.Errorf("file exceeds %d byte limit", maxBytes)
	}
	return raw, nil
}

// OpenFile authenticates as the TOS user. The caller owns the response body.
// Streaming avoids applying the JSON API response cap to large downloads.
func (c *Client) OpenFile(ctx context.Context, path string) (io.ReadCloser, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for attempt := 0; attempt < 2; attempt++ {
		if !c.loggedIn {
			if err := c.Login(); err != nil {
				return nil, err
			}
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.url("/v2/fileManage/fileDownload?paths="+url.QueryEscape(path)), nil)
		if err != nil {
			return nil, err
		}
		resp, err := c.send(req)
		if err != nil {
			return nil, err
		}
		expired := resp.StatusCode == 401 || resp.StatusCode == 403
		if resp.StatusCode == 200 {
			if resp.Header.Get("Content-Disposition") != "" || !strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
				return resp.Body, nil
			}
			raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
			resp.Body.Close()
			if err != nil {
				return nil, err
			}
			expired = isAuthFailure(raw)
			if !expired {
				var reply struct {
					Code *bool
					Msg  string
				}
				if json.Unmarshal(raw, &reply) == nil && reply.Code != nil && !*reply.Code {
					return nil, fmt.Errorf("TOS refused file read: %.160s", reply.Msg)
				}
				return nil, errors.New("unexpected TOS download response")
			}
		} else {
			resp.Body.Close()
		}
		if !expired {
			return nil, fmt.Errorf("TOS download HTTP %d", resp.StatusCode)
		}
		if c.pwd == "" {
			return nil, errors.New("TOS session expired or access denied")
		}
		c.loggedIn = false
	}
	return nil, errors.New("TOS download denied after login")
}
