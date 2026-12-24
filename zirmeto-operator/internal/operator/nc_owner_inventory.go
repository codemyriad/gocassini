package operator

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"strconv"
	"strings"
	"time"
)

// ownerInventoryCacheFor is how long one reading of the owner inventory
// answers for the next ones.
const ownerInventoryCacheFor = 5 * time.Minute

// ownerRecordingNames is a recovery and archive-membership lookup. It is used
// only for file IDs missing from the disposable metadata index; normal lists
// need one caller OCS request and local SQLite reads, with no owner DAV call.
func (c ExAppConfig) ownerRecordingNames(ctx context.Context, client *http.Client) (map[int64]string, error) {
	names, _, err := c.ownerRecordingInventory(ctx, client)
	return names, err
}

// ownerRecordingInventory is ownerRecordingNames with the file id of the
// meetings folder the names were listed from, read from the same PROPFIND
// (and cached with them): 0 when the folder is not there. A caller that
// takes a missing name as a deleted recording compares it with the folder
// it looks the recording up in, because a renamed folder is replaced by a
// new one at the next publish and the cached names can be minutes old.
func (c ExAppConfig) ownerRecordingInventory(ctx context.Context, client *http.Client) (map[int64]string, int64, error) {
	if c.sharePaths != nil {
		c.sharePaths.mu.Lock()
		if time.Now().Before(c.sharePaths.ownerExpires) {
			cached, folder := c.sharePaths.ownerNames, c.sharePaths.ownerFolderID
			c.sharePaths.mu.Unlock()
			return cached, folder, nil
		}
		c.sharePaths.mu.Unlock()
	}
	relDir := ncRecordingsRoot + "/meetings"
	endpoint := c.davFileURL(ncRecordingsOwner, relDir)
	u, err := url.Parse(endpoint)
	if err != nil {
		return nil, 0, err
	}
	requestBody := []byte(`<?xml version="1.0"?><d:propfind xmlns:d="DAV:" xmlns:oc="http://owncloud.org/ns"><d:prop><oc:fileid/><d:resourcetype/></d:prop></d:propfind>`)
	req, err := http.NewRequestWithContext(ctx, "PROPFIND", endpoint, bytes.NewReader(requestBody))
	if err != nil {
		return nil, 0, err
	}
	c.setAppAPIDAVHeadersForUser(req, ncRecordingsOwner)
	req.Header.Set("Depth", "1")
	req.Header.Set("Content-Type", "application/xml")
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer drainClose(resp.Body)
	if resp.StatusCode == http.StatusNotFound {
		return map[int64]string{}, 0, nil
	}
	if resp.StatusCode != http.StatusMultiStatus {
		return nil, 0, fmt.Errorf("owner recording inventory returned %d", resp.StatusCode)
	}
	const maxInventoryBytes = 64 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxInventoryBytes+1))
	if err != nil {
		return nil, 0, err
	}
	if len(raw) > maxInventoryBytes {
		return nil, 0, fmt.Errorf("owner recording inventory exceeds %d bytes", maxInventoryBytes)
	}
	var multi struct {
		Responses []struct {
			Href     string `xml:"href"`
			Propstat []struct {
				Status     string    `xml:"status"`
				FileID     string    `xml:"prop>fileid"`
				Collection *struct{} `xml:"prop>resourcetype>collection"`
			} `xml:"propstat"`
		} `xml:"response"`
	}
	if err := xml.Unmarshal(raw, &multi); err != nil {
		return nil, 0, fmt.Errorf("decode owner recording inventory: %w", err)
	}
	if len(multi.Responses) == 0 {
		return nil, 0, fmt.Errorf("owner recording inventory was empty")
	}
	names := make(map[int64]string, len(multi.Responses))
	var folder int64
	parent := strings.TrimSuffix(u.Path, "/")
	for _, item := range multi.Responses {
		href, parseErr := url.Parse(item.Href)
		if parseErr == nil && strings.TrimSuffix(href.Path, "/") == parent {
			// Depth 1 answers for the folder itself too.
			for _, stat := range item.Propstat {
				if !strings.Contains(stat.Status, " 200 ") || stat.Collection == nil {
					continue
				}
				if id, err := strconv.ParseInt(strings.TrimSpace(stat.FileID), 10, 64); err == nil && id > 0 {
					folder = id
				}
			}
			continue
		}
		if parseErr != nil || path.Dir(strings.TrimSuffix(href.Path, "/")) != parent {
			continue
		}
		name := path.Base(href.Path)
		if !isMeetingFile(name) || path.Base(name) != name {
			continue
		}
		for _, stat := range item.Propstat {
			if !strings.Contains(stat.Status, " 200 ") || stat.Collection != nil {
				continue
			}
			fileID, parseErr := strconv.ParseInt(strings.TrimSpace(stat.FileID), 10, 64)
			if parseErr == nil && fileID > 0 {
				names[fileID] = name
			}
		}
	}
	if c.sharePaths != nil {
		c.sharePaths.mu.Lock()
		c.sharePaths.ownerNames = names
		c.sharePaths.ownerFolderID = folder
		c.sharePaths.ownerExpires = time.Now().Add(ownerInventoryCacheFor)
		c.sharePaths.mu.Unlock()
	}
	return names, folder, nil
}

// cachedOwnerName is what the last archive listing, while still fresh, calls
// the file with this Nextcloud id. It never lists the archive itself.
func (c ExAppConfig) cachedOwnerName(fileID int64) (string, bool) {
	if c.sharePaths == nil || fileID <= 0 {
		return "", false
	}
	c.sharePaths.mu.Lock()
	defer c.sharePaths.mu.Unlock()
	if !time.Now().Before(c.sharePaths.ownerExpires) {
		return "", false
	}
	name, ok := c.sharePaths.ownerNames[fileID]
	return name, ok && name != ""
}
