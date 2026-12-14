package local_fs

import (
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/haierkeys/fast-note-sync-service/pkg/fileurl"
)

func (p *LocalFS) CheckSave() error {
	savePath := p.getSavePath()

	if !fileurl.IsExist(savePath) {
		if err := os.MkdirAll(savePath, os.ModePerm); err != nil {
			return errors.New("failed to create the save-fileurl directory")
		}
	}
	if fileurl.IsPermission(savePath) {
		return errors.New("no permission to upload the save fileurl directory")
	}
	p.IsCheckSave = true
	return nil
}

func (p *LocalFS) getSavePath() string {
	fullPath := filepath.Join(p.Config.SavePath, p.Config.CustomPath)
	return fileurl.PathSuffixCheckAdd(fullPath, string(os.PathSeparator))
}

// SendFile upload file
// SendFile 上传文件
func (p *LocalFS) SendFile(fileKey string, file io.Reader, itype string, modTime time.Time) (string, error) {
	if !p.IsCheckSave {
		if err := p.CheckSave(); err != nil {
			return "", err
		}
	}

	dstFileKey := filepath.Join(p.getSavePath(), fileKey)

	if err := os.MkdirAll(filepath.Dir(dstFileKey), os.ModePerm); err != nil {
		return "", err
	}

	out, err := os.Create(dstFileKey)
	if err != nil {
		return "", err
	}

	_, copyErr := io.Copy(out, file)
	closeErr := out.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}

	if !modTime.IsZero() {
		_ = os.Chtimes(dstFileKey, modTime, modTime)
	}
	return dstFileKey, nil
}

func (p *LocalFS) SendContent(fileKey string, content []byte, modTime time.Time) (string, error) {
	if !p.IsCheckSave {
		if err := p.CheckSave(); err != nil {
			return "", err
		}
	}

	dstFileKey := filepath.Join(p.getSavePath(), fileKey)

	if err := os.MkdirAll(filepath.Dir(dstFileKey), os.ModePerm); err != nil {
		return "", err
	}

	out, err := os.Create(dstFileKey)
	if err != nil {
		return "", err
	}

	_, copyErr := io.Copy(out, bytes.NewReader(content))
	closeErr := out.Close()
	if copyErr != nil {
		return "", copyErr
	}
	if closeErr != nil {
		return "", closeErr
	}

	if !modTime.IsZero() {
		_ = os.Chtimes(dstFileKey, modTime, modTime)
	}
	return dstFileKey, nil
}
