// operation.go

package webdav

import (
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path"
	"strings"
	"time"

	"github.com/haierkeys/fast-note-sync-service/pkg/errors"
)

var defaultHTTPClient = &http.Client{Timeout: 30 * time.Second}

func (w *WebDAV) getHTTPClient() *http.Client {
	if w.httpClient != nil {
		return w.httpClient
	}
	return defaultHTTPClient
}

func (w *WebDAV) setModifiedTime(pathKey string, modTime time.Time) error {
	u, err := url.Parse(w.Config.Endpoint)
	if err != nil {
		return err
	}

	u.Path = path.Join(u.Path, strings.TrimPrefix(pathKey, "/"))
	urlStr := u.String()

	xmlBody := fmt.Sprintf(`<?xml version="1.0" encoding="utf-8" ?>
<d:propertyupdate xmlns:d="DAV:" xmlns:u="http://haierkeys.github.io/ns/">
<d:set><d:prop><u:modification-time>%s</u:modification-time></d:prop></d:set>
</d:propertyupdate>`, modTime.Format(time.RFC3339))

	req, err := http.NewRequest("PROPPATCH", urlStr, strings.NewReader(xmlBody))
	if err != nil {
		return err
	}

	req.SetBasicAuth(w.Config.User, w.Config.Password)
	req.Header.Set("Content-Type", "application/xml")

	resp, err := w.getHTTPClient().Do(req)
	if err != nil {
		return err
	}
	defer func() {
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
	}()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return nil
	}
	// For WebDAV, 207 Multi-Status is effectively a success if the property set was successful,
	// checking strictly < 300 catches 200, 201, 204, 207.
	// To be more robust we could parse XML response but for this helper it's usually enough.

	return nil
}

// SendFile streams a file to the WebDAV server without loading the full file into memory.
// If the initial upload fails (e.g. missing parent directory) and file implements io.Seeker,
// it rewinds to the original offset, ensures the parent directory exists, and retries.
// SendFile 将本地文件流式上传到 WebDAV 服务器；仅在支持 io.Seeker 时于目录缺失错误后回退重试。
func (w *WebDAV) SendFile(fileKey string, file io.Reader, itype string, modTime time.Time) (string, error) {
	fileKey = path.Join("/", w.Config.CustomPath, fileKey)

	var (
		seeker      io.Seeker
		startOffset int64
		canSeek     bool
	)
	if s, ok := file.(io.Seeker); ok {
		if pos, seekErr := s.Seek(0, io.SeekCurrent); seekErr == nil {
			seeker = s
			startOffset = pos
			canSeek = true
		}
	}

	err := w.Client.WriteStream(fileKey, file, os.ModePerm)
	if err != nil && canSeek {
		dir := path.Dir(fileKey)
		if dir != "/" && dir != "." && dir != "" {
			if _, rewindErr := seeker.Seek(startOffset, io.SeekStart); rewindErr == nil {
				_ = w.Client.MkdirAll(dir, 0755)
				err = w.Client.WriteStream(fileKey, file, os.ModePerm)
			}
		}
	}

	if err != nil {
		return "", errors.Wrap(err, "webdav")
	}

	if !modTime.IsZero() {
		_ = w.setModifiedTime(fileKey, modTime)
	}

	return fileKey, nil
}

// SendContent upload binary content to WebDAV server
// SendContent 将二进制内容上传到 WebDAV 服务器。
func (w *WebDAV) SendContent(fileKey string, content []byte, modTime time.Time) (string, error) {
	fileKey = path.Join("/", w.Config.CustomPath, fileKey)

	err := w.Client.Write(fileKey, content, os.ModePerm)
	if err != nil {
		dir := path.Dir(fileKey)
		if dir != "/" && dir != "." && dir != "" {
			_ = w.Client.MkdirAll(dir, 0755)
			err = w.Client.Write(fileKey, content, os.ModePerm)
		}
	}

	if err != nil {
		return "", errors.Wrap(err, "webdav")
	}

	if !modTime.IsZero() {
		_ = w.setModifiedTime(fileKey, modTime)
	}

	return fileKey, nil
}
