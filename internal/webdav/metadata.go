package webdav

import (
	"context"
	"encoding/xml"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"
)

const propfindBody = `<?xml version="1.0" encoding="utf-8"?><d:propfind xmlns:d="DAV:"><d:prop><d:resourcetype/><d:getcontentlength/><d:getlastmodified/><d:creationdate/></d:prop></d:propfind>`
const maxMetadataBytes = 16 << 20

type davProperties struct {
	Type *struct {
		Collection *struct{} `xml:"DAV: collection"`
	} `xml:"DAV: resourcetype"`
	Length   string `xml:"DAV: getcontentlength"`
	Modified string `xml:"DAV: getlastmodified"`
	Created  string `xml:"DAV: creationdate"`
}
type davResponse struct {
	Href   string `xml:"DAV: href"`
	Status string `xml:"DAV: status"`
	Props  []struct {
		Prop   davProperties `xml:"DAV: prop"`
		Status string        `xml:"DAV: status"`
	} `xml:"DAV: propstat"`
}
type davEntry struct {
	name string
	info os.FileInfo
	err  error
}
type fileInfo struct {
	name     string
	size     int64
	mode     os.FileMode
	modified time.Time
}

func (f fileInfo) Name() string       { return f.name }
func (f fileInfo) Size() int64        { return f.size }
func (f fileInfo) Mode() os.FileMode  { return f.mode }
func (f fileInfo) ModTime() time.Time { return f.modified }
func (f fileInfo) IsDir() bool        { return f.mode.IsDir() }
func (f fileInfo) Sys() any           { return nil }

func httpStatus(s string) int {
	fields := strings.Fields(s)
	if len(fields) < 2 || !strings.HasPrefix(fields[0], "HTTP/") {
		return 0
	}
	n, _ := strconv.Atoi(fields[1])
	return n
}

func (c *client) propfind(ctx context.Context, name, depth string) ([]davEntry, error) {
	resp, cleanup, err := c.request(ctx, "PROPFIND", name, strings.NewReader(propfindBody), http.Header{"Depth": {depth}, "Content-Type": {"application/xml; charset=utf-8"}})
	if err != nil {
		return nil, err
	}
	defer cleanup()
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusMultiStatus {
		return nil, responseError("PROPFIND", resp.StatusCode)
	}
	var result struct {
		XMLName   xml.Name      `xml:"DAV: multistatus"`
		Responses []davResponse `xml:"DAV: response"`
	}
	limited := &io.LimitedReader{R: resp.Body, N: maxMetadataBytes + 1}
	decoder := xml.NewDecoder(limited)
	if err := decoder.Decode(&result); err != nil {
		return nil, errors.New("webdav PROPFIND: invalid multistatus XML")
	}
	// Decode a second token to reject trailing documents and bound whitespace too.
	for {
		_, err := decoder.Token()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil || limited.N <= 0 {
			return nil, errors.New("webdav PROPFIND: invalid or oversized multistatus XML")
		}
	}
	if limited.N <= 0 {
		return nil, errors.New("webdav PROPFIND: metadata exceeds size limit")
	}
	entries := make([]davEntry, 0, len(result.Responses))
	for _, item := range result.Responses {
		href, err := url.Parse(strings.TrimSpace(item.Href))
		if err != nil || item.Href == "" {
			return nil, errors.New("webdav PROPFIND: invalid resource href")
		}
		u := resp.Request.URL.ResolveReference(href)
		p, err := c.scopedPath(u)
		if err != nil {
			return nil, errors.New("webdav PROPFIND: resource href leaves the configured root")
		}
		entry := davEntry{name: p}
		if code := httpStatus(item.Status); code != 0 && !succeeded(code) {
			entry.err = responseError("PROPFIND", code)
			entries = append(entries, entry)
			continue
		}
		var props davProperties
		var found bool
		failure := 0
		for _, block := range item.Props {
			code := httpStatus(block.Status)
			if !succeeded(code) {
				if failure == 0 {
					failure = code
				}
				continue
			}
			found = true
			if block.Prop.Type != nil {
				props.Type = block.Prop.Type
			}
			if block.Prop.Length != "" {
				props.Length = block.Prop.Length
			}
			if block.Prop.Modified != "" {
				props.Modified = block.Prop.Modified
			}
			if block.Prop.Created != "" {
				props.Created = block.Prop.Created
			}
		}
		if !found || props.Type == nil {
			if failure != 0 {
				entry.err = responseError("PROPFIND", failure)
			} else {
				entry.err = errors.New("webdav PROPFIND: resource properties are missing")
			}
			entries = append(entries, entry)
			continue
		}
		mode := os.FileMode(0644)
		if props.Type.Collection != nil {
			mode = os.ModeDir | 0755
		}
		var size int64
		if props.Length != "" {
			size, err = strconv.ParseInt(strings.TrimSpace(props.Length), 10, 64)
			if err != nil || size < 0 {
				return nil, errors.New("webdav PROPFIND: invalid content length")
			}
		}
		modified, _ := http.ParseTime(strings.TrimSpace(props.Modified))
		if modified.IsZero() {
			modified, _ = time.Parse(time.RFC3339, strings.TrimSpace(props.Created))
		}
		entry.info = fileInfo{name: path.Base(p), size: size, mode: mode, modified: modified}
		entries = append(entries, entry)
	}
	return entries, nil
}

func (c *client) Stat(name string) (os.FileInfo, error) {
	p, err := virtualPath(name)
	if err != nil {
		return nil, err
	}
	entries, err := c.propfind(context.Background(), p, "0")
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.name == p {
			return e.info, e.err
		}
	}
	return nil, errors.New("webdav PROPFIND: requested resource is missing from response")
}
func (c *client) Lstat(name string) (os.FileInfo, error) { return c.Stat(name) }
func (c *client) ReadDir(name string) ([]os.FileInfo, error) {
	return c.ReadDirContext(context.Background(), name)
}
func (c *client) ReadDirContext(ctx context.Context, name string) ([]os.FileInfo, error) {
	p, err := virtualPath(name)
	if err != nil {
		return nil, err
	}
	entries, err := c.propfind(ctx, p, "1")
	if err != nil {
		return nil, err
	}
	out := make([]os.FileInfo, 0, len(entries))
	seen := map[string]bool{}
	found := false
	for _, e := range entries {
		if e.name == p {
			found = true
			if e.err != nil {
				return nil, e.err
			}
			if !e.info.IsDir() {
				return nil, errors.New("webdav: resource is not a directory")
			}
			continue
		}
		if path.Dir(e.name) != p {
			return nil, errors.New("webdav PROPFIND: response exceeds requested depth")
		}
		if e.err != nil {
			if errors.Is(e.err, fs.ErrNotExist) {
				continue
			}
			return nil, e.err
		}
		if !seen[e.name] {
			out = append(out, e.info)
			seen[e.name] = true
		}
	}
	if !found {
		return nil, errors.New("webdav PROPFIND: directory is missing from response")
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name() < out[j].Name() })
	return out, nil
}
