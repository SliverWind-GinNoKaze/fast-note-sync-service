package service

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"github.com/haierkeys/fast-note-sync-service/pkg/code"
	"github.com/haierkeys/fast-note-sync-service/pkg/safego"
	"go.uber.org/zap"
)

// CloudflareService provides Cloudflare Tunnel service
// CloudflareService 提供 Cloudflare Tunnel 隧道服务
type CloudflareService interface {
	Start(ctx context.Context, token string, logEnabled bool) error
	Stop(ctx context.Context) error
	TunnelURL() string
	// DownloadBinary downloads the cloudflared binary and returns the path or a detailed error
	// DownloadBinary 下载 cloudflared 二进制文件，返回路径或包含手动下载建议的详细错误
	DownloadBinary() (string, error)
	// IsBinaryExist checks if the cloudflared binary exists on the disk
	// IsBinaryExist 检查本地是否存在 cloudflared 隧道二进制程序
	IsBinaryExist() bool
}

type cloudflareService struct {
	mu                  sync.Mutex
	logger              *zap.Logger
	token               string
	logEnabled          bool
	url                 string
	storageDir          string
	downloadURLOverride string
	downloadIsTarGz     bool
	httpClient          *http.Client
	running             bool
	ctx                 context.Context
	cancel              context.CancelFunc
	wg                  sync.WaitGroup
	cmd                 *exec.Cmd
}

// NewCloudflareService creates a new Cloudflare service
// NewCloudflareService 创建一个新的 Cloudflare 服务
func NewCloudflareService(logger *zap.Logger) CloudflareService {
	if logger == nil {
		logger = zap.NewNop()
	}
	return &cloudflareService{
		logger: logger,
	}
}

func (s *cloudflareService) getLogger() *zap.Logger {
	if s.logger != nil {
		return s.logger
	}
	return zap.NewNop()
}

func (s *cloudflareService) getStorageDir() string {
	if s.storageDir != "" {
		return s.storageDir
	}
	return "storage/cloudflared_tunnel"
}

func (s *cloudflareService) getHTTPClient(timeout time.Duration) *http.Client {
	if s.httpClient != nil {
		return s.httpClient
	}
	return &http.Client{Timeout: timeout}
}

// Start starts the Cloudflare tunnel
// Start 启动 Cloudflare 隧道
func (s *cloudflareService) Start(ctx context.Context, token string, logEnabled bool) error {
	if token == "" {
		return fmt.Errorf("cloudflare tunnel token is required")
	}

	s.mu.Lock()
	if s.running {
		s.mu.Unlock()
		return fmt.Errorf("cloudflare tunnel is already running")
	}
	runCtx, runCancel := context.WithCancel(ctx)
	s.running = true
	s.token = token
	s.logEnabled = logEnabled
	s.ctx = runCtx
	s.cancel = runCancel
	s.mu.Unlock()

	s.getLogger().Info("Starting Cloudflare Tunnel service...")

	// Ensure binary exists
	// 确保二进制文件存在
	binPath, err := s.DownloadBinary()
	if err != nil {
		s.mu.Lock()
		if s.ctx == runCtx {
			s.running = false
			s.ctx = nil
			s.cancel = nil
		}
		s.mu.Unlock()
		runCancel()
		return err
	}

	s.mu.Lock()
	if runCtx.Err() != nil {
		if s.ctx == runCtx {
			s.running = false
			s.ctx = nil
			s.cancel = nil
		}
		s.mu.Unlock()
		runCancel()
		return runCtx.Err()
	}
	s.wg.Add(1)
	s.mu.Unlock()

	safego.Go(s.getLogger(), func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			if s.ctx == runCtx {
				s.cmd = nil
				s.running = false
				s.ctx = nil
				s.cancel = nil
			}
			s.mu.Unlock()
			runCancel()
		}()
		if err := s.runTunnelProcess(runCtx, binPath, token, logEnabled); err != nil {
			s.getLogger().Error("Cloudflare Tunnel process failed", zap.Error(err))
		}
	})

	return nil
}

// DownloadBinary implements active download logic
// DownloadBinary 实现主动下载逻辑
func (s *cloudflareService) DownloadBinary() (string, error) {
	storageDir := s.getStorageDir()
	if err := os.MkdirAll(storageDir, 0755); err != nil {
		return "", fmt.Errorf("failed to create storage directory: %w", err)
	}

	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}

	goos := runtime.GOOS
	goarch := runtime.GOARCH
	fileName := fmt.Sprintf("cloudflared-%s-%s%s", goos, goarch, ext)
	binPath := filepath.Join(storageDir, fileName)

	// If file already exists and is executable
	// 如果文件已存在且可执行
	if info, err := os.Stat(binPath); err == nil && !info.IsDir() && info.Size() > 0 {
		return binPath, nil
	}

	// Construct download URL
	// 构造下载链接
	var downloadURL string
	isTarGz := false

	if s.downloadURLOverride != "" {
		downloadURL = s.downloadURLOverride
		isTarGz = s.downloadIsTarGz
	} else {
		// Try to get the latest release tag for direct stable download link
		// 尝试获取最新发布标签以构建稳定的直接下载链接
		tag, err := s.getLatestReleaseTag()
		if err == nil && tag != "" {
			s.getLogger().Info("Found latest cloudflared release tag", zap.String("tag", tag))
			if goos == "darwin" {
				downloadURL = fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/download/%s/cloudflared-darwin-%s.tgz", tag, goarch)
				isTarGz = true
			} else {
				downloadURL = fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/download/%s/%s", tag, fileName)
			}
		} else {
			s.getLogger().Warn("Failed to get latest release tag, fallback to latest download link", zap.Error(err))
			if goos == "darwin" {
				downloadURL = fmt.Sprintf("https://github.com/cloudflare/cloudflared/releases/latest/download/cloudflared-darwin-%s.tgz", goarch)
				isTarGz = true
			} else {
				downloadURL = "https://github.com/cloudflare/cloudflared/releases/latest/download/" + fileName
			}
		}
	}

	s.getLogger().Info("Cloudflared binary not found, attempting to download...", zap.String("url", downloadURL))

	// Execute download
	// 执行下载
	client := s.getHTTPClient(5 * time.Minute)
	resp, err := client.Get(downloadURL)
	if err != nil {
		if code.GetGlobalDefaultLang() == "zh_cn" {
			return "", fmt.Errorf("下载失败:\n%v。 \n[💡 建议] 请手动下载: %s \n并放置于: %s", err, downloadURL, storageDir)
		}
		return "", fmt.Errorf("download failed:\n%v. \n[💡 Suggestion] Please manually download from: %s \nAnd place it in: %s", err, downloadURL, storageDir)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		if code.GetGlobalDefaultLang() == "zh_cn" {
			return "", fmt.Errorf("下载服务器返回状态 %s。 \n[💡 建议] 请手动下载: \n %s \n并放置于: %s", resp.Status, downloadURL, storageDir)
		}
		return "", fmt.Errorf("download server returned %s. \n[💡 Suggestion] Please manually download from:\n %s \nAnd place it in: %s", resp.Status, downloadURL, storageDir)
	}

	if isTarGz {
		// Extract tar.gz atomically via a same-directory temporary file
		// 通过同目录临时文件原子解压 tar.gz
		if err := extractTarGz(resp.Body, binPath); err != nil {
			return "", fmt.Errorf("failed to extract tar.gz: %w", err)
		}
	} else {
		// Stream into a same-directory temp file, verify completeness, chmod, and atomically rename
		// 写入同目录临时文件并校验完整后赋权并原子替换，失败清理临时文件
		if err := writeAtomicBinary(resp.Body, resp.ContentLength, binPath); err != nil {
			return "", fmt.Errorf("failed to save binary: %w", err)
		}
	}

	s.getLogger().Info("Cloudflared binary downloaded successfully", zap.String("path", binPath))
	return binPath, nil
}

// writeAtomicBinary streams r into a temp file in destPath's directory, checks completeness,
// sets executable permissions on Unix, and atomically renames it to destPath.
// Any failure cleans up the temporary file and leaves destPath untouched.
func writeAtomicBinary(r io.Reader, expectedSize int64, destPath string) error {
	dir := filepath.Dir(destPath)
	tmpFile, err := os.CreateTemp(dir, ".cloudflared-tmp-*")
	if err != nil {
		return fmt.Errorf("create temp file: %w", err)
	}
	tmpPath := tmpFile.Name()
	committed := false
	defer func() {
		if !committed {
			_ = tmpFile.Close()
			_ = os.Remove(tmpPath)
		}
	}()

	written, err := io.Copy(tmpFile, r)
	if err != nil {
		return fmt.Errorf("copy binary stream: %w", err)
	}
	if written == 0 {
		return fmt.Errorf("downloaded binary is empty")
	}
	if expectedSize > 0 && written != expectedSize {
		return fmt.Errorf("incomplete download: wrote %d of %d bytes", written, expectedSize)
	}
	if err := tmpFile.Sync(); err != nil {
		return fmt.Errorf("sync temp file: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("close temp file: %w", err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Chmod(tmpPath, 0755); err != nil {
			return fmt.Errorf("chmod temp file: %w", err)
		}
	}
	if err := os.Rename(tmpPath, destPath); err != nil {
		return fmt.Errorf("atomic rename binary: %w", err)
	}
	committed = true
	return nil
}

// runTunnelProcess runs external process
// runTunnelProcess 运行外部进程
func (s *cloudflareService) runTunnelProcess(ctx context.Context, binPath, token string, logEnabled bool) error {
	var writers []io.Writer
	writers = append(writers, os.Stdout)

	var errWriters []io.Writer
	errWriters = append(errWriters, os.Stderr)

	if logEnabled {
		// Ensure system log directory exists
		// 确保统一日志目录存在
		logDir := "storage/logs"
		if err := os.MkdirAll(logDir, 0755); err != nil {
			return fmt.Errorf("failed to create log directory: %w", err)
		}
		logPath := filepath.Join(logDir, "cloudflared_tunnel.log")

		logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0644)
		if err != nil {
			return fmt.Errorf("failed to open cloudflared log file: %w", err)
		}
		defer logFile.Close()

		writers = append(writers, logFile)
		errWriters = append(errWriters, logFile)
		s.getLogger().Info("Cloudflare Tunnel logging enabled", zap.String("logPath", logPath))
	}

	// Using context.WithCancel ensures child processes are killed when the main context is cancelled
	// 使用 context.WithCancel 可以确保主 Context 取消时，子进程也被杀死
	cmd := exec.CommandContext(ctx, binPath, "tunnel", "--no-autoupdate", "run", "--token", token)
	cmd.Stdout = io.MultiWriter(writers...)
	cmd.Stderr = io.MultiWriter(errWriters...)

	s.mu.Lock()
	if ctx.Err() != nil {
		s.mu.Unlock()
		return nil
	}
	s.cmd = cmd
	s.mu.Unlock()

	s.getLogger().Info("Launching cloudflared process...")
	if err := cmd.Start(); err != nil {
		return err
	}

	// Wait for process completion
	// 等待进程结束
	if err := cmd.Wait(); err != nil && ctx.Err() == nil {
		return fmt.Errorf("cloudflared exited unexpectedly: %w", err)
	}

	return nil
}

// Stop stops the Cloudflare tunnel
// Stop 停止 Cloudflare 隧道
func (s *cloudflareService) Stop(ctx context.Context) error {
	s.getLogger().Info("Shutting down Cloudflare Tunnel service...")

	s.mu.Lock()
	cancel := s.cancel
	s.cancel = nil
	s.mu.Unlock()

	if cancel != nil {
		cancel()
	}

	done := make(chan struct{})
	safego.Go(s.getLogger(), func() {
		s.wg.Wait()
		close(done)
	})

	select {
	case <-done:
		s.getLogger().Info("Cloudflare Tunnel process terminated")
	case <-ctx.Done():
		s.getLogger().Warn("Cloudflare Tunnel shutdown timed out")
	}

	return nil
}

// TunnelURL returns the current tunnel URL
// TunnelURL 返回当前隧道 URL
func (s *cloudflareService) TunnelURL() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.url
}

// extractTarGz extracts the cloudflared binary from tar.gz stream into a same-directory
// temporary file, verifies completeness, sets executable permissions, and atomically renames it to destPath.
// extractTarGz 从 tar.gz 流中解压出 cloudflared 二进制至同目录临时文件，校验完整并赋权后原子替换到 destPath。
func extractTarGz(gzipStream io.Reader, destPath string) error {
	uncompressedStream, err := gzip.NewReader(gzipStream)
	if err != nil {
		return fmt.Errorf("NewReader failed: %w", err)
	}
	defer uncompressedStream.Close()

	tarReader := tar.NewReader(uncompressedStream)

	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			break // End of tar archive
		}
		if err != nil {
			return fmt.Errorf("Next() failed: %w", err)
		}

		if filepath.Base(header.Name) == "cloudflared" && header.Typeflag == tar.TypeReg {
			if err := writeAtomicBinary(tarReader, header.Size, destPath); err != nil {
				return fmt.Errorf("extract cloudflared binary failed: %w", err)
			}
			return nil
		}
	}
	return fmt.Errorf("cloudflared binary not found in the archive")
}

// getLatestReleaseTag gets the latest release tag name of cloudflared from GitHub redirect
// getLatestReleaseTag 从 GitHub 重定向响应中获取最新的 cloudflared 发布标签名称
func (s *cloudflareService) getLatestReleaseTag() (string, error) {
	client := &http.Client{
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
		Timeout: 10 * time.Second,
	}

	resp, err := client.Head("https://github.com/cloudflare/cloudflared/releases/latest")
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound && resp.StatusCode != http.StatusMovedPermanently {
		return "", fmt.Errorf("unexpected status code: %d", resp.StatusCode)
	}

	location := resp.Header.Get("Location")
	if location == "" {
		return "", fmt.Errorf("location header not found")
	}

	// Example: https://github.com/cloudflare/cloudflared/releases/tag/2026.5.2
	_, version := filepath.Split(location)
	if version == "" {
		return "", fmt.Errorf("invalid location format: %s", location)
	}

	return version, nil
}

// IsBinaryExist checks if the cloudflared binary exists on the disk
// IsBinaryExist 检查本地是否存在 cloudflared 隧道二进制程序
func (s *cloudflareService) IsBinaryExist() bool {
	storageDir := s.getStorageDir()
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	fileName := fmt.Sprintf("cloudflared-%s-%s%s", runtime.GOOS, runtime.GOARCH, ext)
	binPath := filepath.Join(storageDir, fileName)
	info, err := os.Stat(binPath)
	return err == nil && !info.IsDir() && info.Size() > 0
}
