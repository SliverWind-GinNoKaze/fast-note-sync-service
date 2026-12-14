package api_router

import (
	"bytes"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	svcmocks "github.com/haierkeys/fast-note-sync-service/internal/service/mocks"
	pkgapp "github.com/haierkeys/fast-note-sync-service/pkg/app"
	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/util"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

// newFileTestContext creates a gin.Context suitable for FileHandler tests.
func newFileTestContext(method, url, body string, uid int64) (*gin.Context, *httptest.ResponseRecorder) {
	w := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, url, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, url, nil)
	}
	req.Header.Set("X-Client", "Web")

	c, _ := gin.CreateTestContext(w)
	c.Request = req
	if uid > 0 {
		c.Set("user_token", &pkgapp.UserEntity{UID: uid})
	}
	return c, w
}

func newTestFileHandler(fileSvc *svcmocks.MockFileService) *FileHandler {
	testApp := app.NewTestApp(&app.Services{
		FileService: fileSvc,
	})
	fileSvc.On("WithClient", mock.Anything, mock.Anything, mock.Anything).Return(fileSvc)
	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	return NewFileHandler(testApp, wss)
}

// TestFileHandler_Get_Success verifies successful file fetch
// TestFileHandler_Get_Success 验证成功获取文件
func TestFileHandler_Get_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockFileService)

	mockData := &dto.FileDTO{
		ID:       1,
		Path:     "file1.jpg",
		PathHash: "h1",
	}

	mockSvc.On("Get", mock.Anything, int64(1), mock.AnythingOfType("*dto.FileGetRequest")).
		Return(mockData, nil)

	handler := newTestFileHandler(mockSvc)
	c, w := newFileTestContext("GET", "/api/file/info?vault=main&path=file1.jpg", "", 1)

	handler.Get(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
}

// TestFileHandler_List_Success verifies successful file list fetch
// TestFileHandler_List_Success 验证成功获取文件列表
func TestFileHandler_List_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockFileService)

	listData := []*dto.FileDTO{
		{ID: 1, Path: "f1.jpg"},
		{ID: 2, Path: "f2.png"},
	}

	mockSvc.On("List", mock.Anything, int64(1), mock.AnythingOfType("*dto.FileListRequest"), mock.AnythingOfType("*app.Pager")).
		Return(listData, 2, nil)

	handler := newTestFileHandler(mockSvc)
	c, w := newFileTestContext("GET", "/api/files?vault=main&page=1", "", 1)

	handler.List(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
}

// TestFileHandler_Delete_Success verifies successful file deletion
// TestFileHandler_Delete_Success 验证成功删除文件
func TestFileHandler_Delete_Success(t *testing.T) {
	mockSvc := new(svcmocks.MockFileService)

	deletedFile := &dto.FileDTO{ID: 3, Path: "f3.zip"}
	mockSvc.On("Delete", mock.Anything, int64(1), mock.AnythingOfType("*dto.FileDeleteRequest")).
		Return(deletedFile, nil)

	handler := newTestFileHandler(mockSvc)
	body := `{"vault":"main", "path":"f3.zip", "pathHash":"f3_hash"}`
	c, w := newFileTestContext("DELETE", "/api/file", body, 1)

	handler.Delete(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.Success.Code())
}

func TestFileHandler_Upload_RejectsInvalidPath(t *testing.T) {
	mockSvc := new(svcmocks.MockFileService)
	testApp := app.NewTestApp(&app.Services{FileService: mockSvc})
	wss := pkgapp.NewWebsocketServer(pkgapp.WSConfig{}, testApp)
	handler := NewFileHandler(testApp, wss)

	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	require.NoError(t, writer.WriteField("vault", "main"))
	require.NoError(t, writer.WriteField("path", "../etc/passwd"))
	part, err := writer.CreateFormFile("file", "passwd")
	require.NoError(t, err)
	_, err = part.Write([]byte("evil"))
	require.NoError(t, err)
	require.NoError(t, writer.Close())

	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/file", &body)
	req.Header.Set("Content-Type", writer.FormDataContentType())
	c, _ := gin.CreateTestContext(w)
	c.Request = req
	c.Set("user_token", &pkgapp.UserEntity{UID: 1})

	handler.Upload(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assertResponseCode(t, w, code.ErrorInvalidPath.Code())
	mockSvc.AssertNotCalled(t, "UpdateOrCreate", mock.Anything, mock.Anything, mock.Anything, mock.Anything)
}

func TestHashTempFile_MatchesEncodeHash32BytesForSmallAndLargeFiles(t *testing.T) {
	tmpDir := t.TempDir()

	for _, tc := range []struct {
		name string
		size int
	}{
		{"empty", 0},
		{"small", 12345},
		{"large_over_10mb", util.FileHashThreshold + 4096},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := make([]byte, tc.size)
			for i := range data {
				data[i] = byte((i*31 + 7) & 0xff)
			}
			p := filepath.Join(tmpDir, tc.name+".bin")
			require.NoError(t, os.WriteFile(p, data, 0644))

			got, err := hashTempFile(p)
			require.NoError(t, err)
			assert.Equal(t, util.EncodeHash32Bytes(data), got)
		})
	}
}

func TestFileHandler_GetInfo_SetsSecureHeaders(t *testing.T) {
	tmpDir := t.TempDir()
	htmlPath := filepath.Join(tmpDir, "doc.html")
	require.NoError(t, os.WriteFile(htmlPath, []byte("<html><script>alert(1)</script></html>"), 0644))

	mockSvc := new(svcmocks.MockFileService)
	mockSvc.On("GetContentInfo", mock.Anything, int64(1), mock.AnythingOfType("*dto.FileGetRequest")).
		Return(htmlPath, "text/html; charset=utf-8", time.Now().UnixMilli(), `"etag"`, "doc.html", nil)

	handler := newTestFileHandler(mockSvc)
	c, w := newFileTestContext("GET", "/api/file?vault=main&path=doc.html", "", 1)

	handler.GetInfo(c)

	assert.Equal(t, http.StatusOK, w.Code)
	assert.Equal(t, "nosniff", w.Header().Get("X-Content-Type-Options"))
	assert.Equal(t, "private, no-cache", w.Header().Get("Cache-Control"))
	assert.Equal(t, "sandbox", w.Header().Get("Content-Security-Policy"))
	assert.Contains(t, w.Header().Get("Content-Disposition"), "attachment")
}
