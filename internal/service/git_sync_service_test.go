package service

import (
	"context"
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-git/go-git/v5"
	"github.com/go-git/go-git/v5/config"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	appconfig "github.com/haierkeys/fast-note-sync-service/internal/config"
	"github.com/haierkeys/fast-note-sync-service/internal/domain"
	domainmocks "github.com/haierkeys/fast-note-sync-service/internal/domain/mocks"
	"github.com/haierkeys/fast-note-sync-service/internal/dto"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func initBareGitRepo(t *testing.T) string {
	t.Helper()
	bareDir := filepath.Join(t.TempDir(), "remote.git")
	_, err := git.PlainInit(bareDir, true)
	require.NoError(t, err)
	return bareDir
}

func commitFileToRepo(t *testing.T, repo *git.Repository, wt *git.Worktree, relPath, content, msg string) plumbing.Hash {
	t.Helper()
	full := filepath.Join(wt.Filesystem.Root(), relPath)
	require.NoError(t, os.MkdirAll(filepath.Dir(full), 0o755))
	require.NoError(t, os.WriteFile(full, []byte(content), 0o644))
	_, err := wt.Add(relPath)
	require.NoError(t, err)
	h, err := wt.Commit(msg, &git.CommitOptions{
		Author: &object.Signature{Name: "Tester", Email: "tester@example.com", When: time.Now()},
	})
	require.NoError(t, err)
	return h
}

func TestGitSyncService_ValidateRepoURL_PrivateNetworkAndAllowedHosts(t *testing.T) {
	t.Run("default config blocks private networks and file protocol", func(t *testing.T) {
		assert.Error(t, validateRepoURLWithConfig("http://127.0.0.1:3000/org/repo.git", &appconfig.GitConfig{}))
		assert.Error(t, validateRepoURLWithConfig("http://192.168.1.50/org/repo.git", &appconfig.GitConfig{}))
		assert.Error(t, validateRepoURLWithConfig("https://10.0.0.5/org/repo.git", &appconfig.GitConfig{}))
		assert.Error(t, validateRepoURLWithConfig("http://localhost:8080/repo.git", &appconfig.GitConfig{}))
		assert.Error(t, validateRepoURLWithConfig("file:///tmp/repo.git", &appconfig.GitConfig{}))
		assert.NoError(t, validateRepoURLWithConfig("https://github.com/org/repo.git", &appconfig.GitConfig{}))
		assert.NoError(t, validateRepoURLWithConfig("git@github.com:org/repo.git", &appconfig.GitConfig{}))
	})

	t.Run("AllowPrivateNetwork permits private HTTP(S) while still blocking file://", func(t *testing.T) {
		cfg := &appconfig.GitConfig{AllowPrivateNetwork: true}
		assert.NoError(t, validateRepoURLWithConfig("http://127.0.0.1:3000/org/repo.git", cfg))
		assert.NoError(t, validateRepoURLWithConfig("http://192.168.1.50/org/repo.git", cfg))
		assert.NoError(t, validateRepoURLWithConfig("http://localhost:3000/org/repo.git", cfg))
		assert.Error(t, validateRepoURLWithConfig("file:///etc/passwd", cfg))
	})

	t.Run("AllowedHosts permits exact host, wildcard domain, IP, and CIDR only", func(t *testing.T) {
		cfg := &appconfig.GitConfig{
			AllowedHosts: []string{
				"192.168.10.0/24",
				"10.1.2.3",
				"gitea.local:3000",
				"*.corp.internal",
			},
		}
		assert.NoError(t, validateRepoURLWithConfig("http://192.168.10.42:3000/a/b.git", cfg))
		assert.NoError(t, validateRepoURLWithConfig("http://10.1.2.3/a/b.git", cfg))
		assert.NoError(t, validateRepoURLWithConfig("http://gitea.local:3000/a/b.git", cfg))
		assert.NoError(t, validateRepoURLWithConfig("https://git.corp.internal/a/b.git", cfg))

		// Disallowed private targets remain blocked
		assert.Error(t, validateRepoURLWithConfig("http://192.168.11.42/a/b.git", cfg))
		assert.Error(t, validateRepoURLWithConfig("http://10.1.2.4/a/b.git", cfg))
		assert.Error(t, validateRepoURLWithConfig("http://127.0.0.1:3000/a/b.git", cfg))
		assert.Error(t, validateRepoURLWithConfig("file:///tmp/repo.git", cfg))
	})
}

func TestGitSyncService_UpdateConfig_PreservesPasswordWhenEmpty(t *testing.T) {
	repo := new(domainmocks.MockGitSyncRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	vaultRepo.On("GetByName", mock.Anything, "notes", int64(1)).Return(&domain.Vault{ID: 7, Name: "notes"}, nil)
	vaultRepo.On("GetByID", mock.Anything, int64(7), int64(1)).Return(&domain.Vault{ID: 7, Name: "notes"}, nil)

	existing := &domain.GitSyncConfig{
		ID:       5,
		UID:      1,
		VaultID:  7,
		RepoURL:  "https://example.com/old.git",
		Username: "alice",
		Password: "super-secret-token",
		Branch:   "main",
	}
	repo.On("GetByID", mock.Anything, int64(5), int64(1)).Return(existing, nil).Once()

	var savedConf *domain.GitSyncConfig
	repo.On("Save", mock.Anything, mock.Anything, int64(1)).Run(func(args mock.Arguments) {
		c := args.Get(1).(*domain.GitSyncConfig)
		copied := *c
		savedConf = &copied
	}).Return(existing, nil).Once()

	svc := NewGitSyncService(
		repo,
		new(domainmocks.MockNoteRepository),
		new(domainmocks.MockFolderRepository),
		new(domainmocks.MockFileRepository),
		vaultRepo,
		new(domainmocks.MockSettingRepository),
		&appconfig.GitConfig{},
		zap.NewNop(),
	)

	res, err := svc.UpdateConfig(context.Background(), 1, &dto.GitSyncConfigRequest{
		ID:       5,
		Vault:    "notes",
		RepoURL:  "https://example.com/new.git",
		Username: "alice",
		Password: "", // omitted in edit mode
		Branch:   "main",
	})
	require.NoError(t, err)
	require.NotNil(t, savedConf)
	assert.Equal(t, "super-secret-token", savedConf.Password, "existing password must be preserved when edit omits password")
	assert.Equal(t, "", res.Password, "DTO response must still mask password")
	repo.AssertExpectations(t)
}

func TestGitSyncService_Validate_EditModeReusesStoredPassword(t *testing.T) {
	var gotAuthHeader atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuthHeader.Store(r.Header.Get("Authorization"))
		// Return empty git smart HTTP advertisement so go-git treats it as an empty remote repo (validation success)
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("001e# service=git-upload-pack\n00000000"))
	}))
	defer srv.Close()

	repo := new(domainmocks.MockGitSyncRepository)
	repo.On("GetByID", mock.Anything, int64(9), int64(42)).Return(&domain.GitSyncConfig{
		ID:       9,
		UID:      42,
		RepoURL:  srv.URL + "/repo.git",
		Username: "alice",
		Password: "stored-pat-value",
		Branch:   "main",
	}, nil).Once()

	svc := NewGitSyncService(
		repo,
		new(domainmocks.MockNoteRepository),
		new(domainmocks.MockFolderRepository),
		new(domainmocks.MockFileRepository),
		new(domainmocks.MockVaultRepository),
		new(domainmocks.MockSettingRepository),
		&appconfig.GitConfig{AllowPrivateNetwork: true},
		zap.NewNop(),
	)

	ctx := WithGitSyncValidateUID(context.Background(), 42)
	err := svc.Validate(ctx, &dto.GitSyncValidateRequest{
		ID:       9,
		RepoURL:  srv.URL + "/repo.git",
		Username: "alice",
		Password: "", // empty in edit mode -> must reuse DB password
		Branch:   "main",
	})
	require.NoError(t, err)

	expectedHeader := "Basic " + base64.StdEncoding.EncodeToString([]byte("alice:stored-pat-value"))
	assert.Equal(t, expectedHeader, gotAuthHeader.Load())
	repo.AssertExpectations(t)
}

func TestGitSyncService_EmptyRemoteInitAndPushCustomBranchAndSyncStartWatermark(t *testing.T) {
	bareRemote := initBareGitRepo(t)

	repo := new(domainmocks.MockGitSyncRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	settingRepo := new(domainmocks.MockSettingRepository)

	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(1)).Return(&domain.Vault{ID: 1, Name: "main"}, nil)

	var beforeExportTime time.Time
	noteRepo.On("ListByUpdatedTimestampPage", mock.Anything, int64(0), int64(1), int64(1), 0, gitSyncBatchSize).Run(func(_ mock.Arguments) {
		beforeExportTime = time.Now()
		// Simulate slow export/push window so syncStart vs endTime is clearly distinguishable
		time.Sleep(40 * time.Millisecond)
	}).Return([]*domain.Note{
		{ID: 1, Path: "welcome", Content: "hello git", Mtime: time.Now().UnixMilli()},
	}, nil)
	fileRepo.On("ListByUpdatedTimestampPage", mock.Anything, int64(0), int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.File{}, nil)

	var finalSaved *domain.GitSyncConfig
	repo.On("Save", mock.Anything, mock.Anything, int64(1)).Run(func(args mock.Arguments) {
		c := args.Get(1).(*domain.GitSyncConfig)
		copied := *c
		if copied.LastStatus == domain.GitSyncStatusSuccess {
			finalSaved = &copied
		}
	}).Return(&domain.GitSyncConfig{}, nil)
	repo.On("CreateHistory", mock.Anything, mock.Anything, int64(1)).Return(&domain.GitSyncHistory{}, nil)

	svc := NewGitSyncService(repo, noteRepo, new(domainmocks.MockFolderRepository), fileRepo, vaultRepo, settingRepo, &appconfig.GitConfig{
		Name:  "Test Bot",
		Email: "bot@example.com",
	}, zap.NewNop()).(*gitSyncService)
	svc.workspaceRoot = t.TempDir()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = svc.Shutdown(ctx)
	}()

	conf := &domain.GitSyncConfig{
		ID:      11,
		UID:     1,
		VaultID: 1,
		RepoURL: bareRemote,
		Branch:  "notes",
	}

	svc.syncTask(context.Background(), conf)
	afterSyncTime := time.Now()

	require.NotNil(t, finalSaved)
	assert.Equal(t, int64(domain.GitSyncStatusSuccess), finalSaved.LastStatus)
	require.NotNil(t, finalSaved.LastSyncTime)
	// Watermark MUST be captured before DB export (not endTime)
	assert.False(t, finalSaved.LastSyncTime.After(beforeExportTime),
		"LastSyncTime (%v) must be <= beforeExportTime (%v)", finalSaved.LastSyncTime, beforeExportTime)
	assert.True(t, finalSaved.LastSyncTime.Before(afterSyncTime.Add(-20*time.Millisecond)),
		"LastSyncTime must be syncStart, not endTime")

	// Verify bare remote now has refs/heads/notes with welcome.md
	bareRepo, err := git.PlainOpen(bareRemote)
	require.NoError(t, err)
	ref, err := bareRepo.Reference(plumbing.NewBranchReferenceName("notes"), true)
	require.NoError(t, err)
	commitObj, err := bareRepo.CommitObject(ref.Hash())
	require.NoError(t, err)
	fileObj, err := commitObj.File("welcome.md")
	require.NoError(t, err)
	contents, err := fileObj.Contents()
	require.NoError(t, err)
	assert.Equal(t, "hello git", contents)
}

func TestGitSyncService_RetriesUnpushedCommitWithoutDBChanges(t *testing.T) {
	remotePath := initBareGitRepo(t)
	branch := plumbing.NewBranchReferenceName("notes")
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(1)).Return(&domain.Vault{ID: 1}, nil)
	noteRepo.On("ListByUpdatedTimestampPage", mock.Anything, int64(0), int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.Note{}, nil)
	fileRepo.On("ListByUpdatedTimestampPage", mock.Anything, int64(0), int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.File{}, nil)
	svc := NewGitSyncService(new(domainmocks.MockGitSyncRepository), noteRepo, new(domainmocks.MockFolderRepository),
		fileRepo, vaultRepo, new(domainmocks.MockSettingRepository), &appconfig.GitConfig{}, zap.NewNop()).(*gitSyncService)
	svc.workspaceRoot = t.TempDir()
	conf := &domain.GitSyncConfig{ID: 22, UID: 1, VaultID: 1, RepoURL: remotePath, Branch: "notes"}

	local, err := git.PlainInit(svc.getWorkspacePath(conf.UID, conf.ID), false)
	require.NoError(t, err)
	require.NoError(t, local.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branch)))
	_, err = local.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{remotePath}})
	require.NoError(t, err)
	wt, err := local.Worktree()
	require.NoError(t, err)
	commitFileToRepo(t, local, wt, "note.md", "first", "initial commit")
	require.NoError(t, local.Push(&git.PushOptions{RefSpecs: []config.RefSpec{"refs/heads/notes:refs/heads/notes"}}))
	unpushed := commitFileToRepo(t, local, wt, "note.md", "second", "pending push")

	_, err = svc.doSync(context.Background(), conf)
	require.NoError(t, err)
	remote, err := git.PlainOpen(remotePath)
	require.NoError(t, err)
	ref, err := remote.Reference(branch, true)
	require.NoError(t, err)
	require.Equal(t, unpushed, ref.Hash(), "push the exact pending commit without an extra commit")
	_, err = svc.doSync(context.Background(), conf)
	require.ErrorIs(t, err, errNoChanges, "once synchronized, an unchanged workspace remains a no-op")
}

func TestGitSyncService_NonFastForward_SelfHealsAndPushes(t *testing.T) {
	bareRemote := initBareGitRepo(t)
	branch := "main"
	branchRef := plumbing.NewBranchReferenceName(branch)

	// 1. Seed bare remote with an initial commit on main from a temporary peer clone
	peerDir := filepath.Join(t.TempDir(), "peer")
	peerRepo, err := git.PlainInit(peerDir, false)
	require.NoError(t, err)
	require.NoError(t, peerRepo.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, branchRef)))
	_, err = peerRepo.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{bareRemote}})
	require.NoError(t, err)
	peerWT, err := peerRepo.Worktree()
	require.NoError(t, err)
	commitFileToRepo(t, peerRepo, peerWT, "base.md", "base", "initial commit")
	require.NoError(t, peerRepo.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec("refs/heads/main:refs/heads/main")},
	}))

	// 2. Prepare service workspace cloned from bareRemote, then create a diverged local unpushed commit
	wsRoot := t.TempDir()
	wsPath := filepath.Join(wsRoot, "1", "22")
	wsRepo, err := git.PlainClone(wsPath, false, &git.CloneOptions{
		URL:           bareRemote,
		ReferenceName: branchRef,
		SingleBranch:  true,
	})
	require.NoError(t, err)
	wsWT, err := wsRepo.Worktree()
	require.NoError(t, err)
	commitFileToRepo(t, wsRepo, wsWT, "orphan_local.md", "stuck local commit", "unpushed local commit")

	// 3. Peer pushes a new commit to bareRemote so local workspace and remote have diverged (non-fast-forward)
	commitFileToRepo(t, peerRepo, peerWT, "remote_peer.md", "from peer", "peer commit")
	require.NoError(t, peerRepo.Push(&git.PushOptions{
		RemoteName: "origin",
		RefSpecs:   []config.RefSpec{config.RefSpec("refs/heads/main:refs/heads/main")},
	}))

	// 4. Run doSync — must detect non-fast-forward, fetch + hard-reset to remote baseline, re-mirror DB, commit & push!
	repo := new(domainmocks.MockGitSyncRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)
	settingRepo := new(domainmocks.MockSettingRepository)

	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(1)).Return(&domain.Vault{ID: 1, Name: "v"}, nil)
	// Because self-heal resets workspace to remote baseline, it must force full mirror (ts == 0)
	noteRepo.On("ListByUpdatedTimestampPage", mock.Anything, int64(0), int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.Note{
		{ID: 1, Path: "fresh.md", Content: "latest from db", Mtime: time.Now().UnixMilli()},
	}, nil)
	fileRepo.On("ListByUpdatedTimestampPage", mock.Anything, int64(0), int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.File{}, nil)

	svc := NewGitSyncService(repo, noteRepo, new(domainmocks.MockFolderRepository), fileRepo, vaultRepo, settingRepo, &appconfig.GitConfig{}, zap.NewNop()).(*gitSyncService)
	svc.workspaceRoot = wsRoot

	lastSync := time.Now().Add(-time.Hour)
	conf := &domain.GitSyncConfig{
		ID:           22,
		UID:          1,
		VaultID:      1,
		RepoURL:      bareRemote,
		Branch:       branch,
		LastSyncTime: &lastSync,
	}

	syncStart, err := svc.doSync(context.Background(), conf)
	require.NoError(t, err)
	assert.False(t, syncStart.IsZero())

	// Verify remote now contains both peer's commit file and DB's fresh.md, and does NOT contain orphan_local.md
	bareRepo, err := git.PlainOpen(bareRemote)
	require.NoError(t, err)
	ref, err := bareRepo.Reference(branchRef, true)
	require.NoError(t, err)
	headCommit, err := bareRepo.CommitObject(ref.Hash())
	require.NoError(t, err)

	fFresh, err := headCommit.File("fresh.md")
	require.NoError(t, err)
	cFresh, _ := fFresh.Contents()
	assert.Equal(t, "latest from db", cFresh)

	_, err = headCommit.File("remote_peer.md")
	assert.NoError(t, err)
	_, err = headCommit.File("orphan_local.md")
	assert.Error(t, err, "discarded diverged local commit file should not be pushed")
}

func TestGitSyncService_ExistingWorkspace_SyncsRemoteURLAndBranch(t *testing.T) {
	bareRemoteA := initBareGitRepo(t)
	bareRemoteB := initBareGitRepo(t)

	wsRoot := t.TempDir()
	wsPath := filepath.Join(wsRoot, "1", "33")
	r, err := git.PlainInit(wsPath, false)
	require.NoError(t, err)
	_, err = r.CreateRemote(&config.RemoteConfig{Name: "origin", URLs: []string{bareRemoteA}})
	require.NoError(t, err)
	require.NoError(t, r.Storer.SetReference(plumbing.NewSymbolicReference(plumbing.HEAD, plumbing.NewBranchReferenceName("master"))))

	svc := NewGitSyncService(
		new(domainmocks.MockGitSyncRepository),
		new(domainmocks.MockNoteRepository),
		new(domainmocks.MockFolderRepository),
		new(domainmocks.MockFileRepository),
		new(domainmocks.MockVaultRepository),
		new(domainmocks.MockSettingRepository),
		&appconfig.GitConfig{},
		zap.NewNop(),
	).(*gitSyncService)
	svc.workspaceRoot = wsRoot

	conf := &domain.GitSyncConfig{ID: 33, UID: 1, RepoURL: bareRemoteB, Branch: "notes"}
	opened, _, err := svc.openOrInitWorkspaceRepo(context.Background(), conf, wsPath, "notes", plumbing.NewBranchReferenceName("notes"), nil)
	require.NoError(t, err)

	rem, err := opened.Remote("origin")
	require.NoError(t, err)
	assert.Equal(t, []string{bareRemoteB}, rem.Config().URLs)

	headRef, err := opened.Storer.Reference(plumbing.HEAD)
	require.NoError(t, err)
	assert.Equal(t, plumbing.NewBranchReferenceName("notes"), headRef.Target())
}

func TestGitSyncService_ConcurrentExecuteAndCleanWorkspace_Serialized(t *testing.T) {
	bareRemote := initBareGitRepo(t)

	repo := new(domainmocks.MockGitSyncRepository)
	noteRepo := new(domainmocks.MockNoteRepository)
	fileRepo := new(domainmocks.MockFileRepository)
	vaultRepo := new(domainmocks.MockVaultRepository)

	conf := &domain.GitSyncConfig{ID: 55, UID: 1, VaultID: 1, RepoURL: bareRemote, Branch: "main"}
	repo.On("GetByID", mock.Anything, int64(55), int64(1)).Return(conf, nil)
	repo.On("Save", mock.Anything, mock.Anything, int64(1)).Return(conf, nil)
	repo.On("CreateHistory", mock.Anything, mock.Anything, int64(1)).Return(&domain.GitSyncHistory{}, nil)
	repo.On("DeleteHistory", mock.Anything, int64(1), int64(55)).Return(nil)
	vaultRepo.On("GetByID", mock.Anything, int64(1), int64(1)).Return(&domain.Vault{ID: 1, Name: "v"}, nil)
	noteRepo.On("ListByUpdatedTimestampPage", mock.Anything, mock.Anything, int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.Note{
		{ID: 1, Path: "n.md", Content: "abc", Mtime: time.Now().UnixMilli()},
	}, nil)
	fileRepo.On("ListByUpdatedTimestampPage", mock.Anything, mock.Anything, int64(1), int64(1), 0, gitSyncBatchSize).Return([]*domain.File{}, nil)

	svc := NewGitSyncService(repo, noteRepo, new(domainmocks.MockFolderRepository), fileRepo, vaultRepo, new(domainmocks.MockSettingRepository), &appconfig.GitConfig{}, zap.NewNop()).(*gitSyncService)
	svc.workspaceRoot = t.TempDir()

	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = svc.ExecuteSync(context.Background(), 1, 55)
		}()
	}
	wg.Wait()

	require.NoError(t, svc.CleanWorkspace(context.Background(), 1, 55))
	assert.NoDirExists(t, svc.getWorkspacePath(1, 55))

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	require.NoError(t, svc.Shutdown(shutdownCtx))
}

func TestGitSyncService_ProcessNotesAndSettings_ClosesFileAndOverwritesCleanly(t *testing.T) {
	svc := NewGitSyncService(
		new(domainmocks.MockGitSyncRepository),
		new(domainmocks.MockNoteRepository),
		new(domainmocks.MockFolderRepository),
		new(domainmocks.MockFileRepository),
		new(domainmocks.MockVaultRepository),
		new(domainmocks.MockSettingRepository),
		&appconfig.GitConfig{},
		zap.NewNop(),
	).(*gitSyncService)

	ws := t.TempDir()

	// Initial write
	changed, err := svc.processNotesBatch([]*domain.Note{
		{Path: "a.md", Content: "v1", Mtime: time.Now().UnixMilli()},
	}, ws)
	require.NoError(t, err)
	assert.True(t, changed)

	// Identical content -> skipped
	changed, err = svc.processNotesBatch([]*domain.Note{
		{Path: "a.md", Content: "v1", Mtime: time.Now().UnixMilli()},
	}, ws)
	require.NoError(t, err)
	assert.False(t, changed)

	// Updated content -> overwritten cleanly
	changed, err = svc.processNotesBatch([]*domain.Note{
		{Path: "a.md", Content: "v2", Mtime: time.Now().UnixMilli()},
	}, ws)
	require.NoError(t, err)
	assert.True(t, changed)
	b, err := os.ReadFile(filepath.Join(ws, "a.md"))
	require.NoError(t, err)
	assert.Equal(t, "v2", string(b))

	// Settings batch identical & update
	cfg := &domain.GitSyncConfig{IncludeConfig: true, ConfigSyncRules: []string{".obsidian/app.json"}}
	changed, err = svc.processSettingsBatch([]*domain.Setting{
		{Path: ".obsidian/app.json", Content: `{"a":1}`},
	}, cfg, ws)
	require.NoError(t, err)
	assert.True(t, changed)

	changed, err = svc.processSettingsBatch([]*domain.Setting{
		{Path: ".obsidian/app.json", Content: `{"a":2}`},
	}, cfg, ws)
	require.NoError(t, err)
	assert.True(t, changed)
	sb, err := os.ReadFile(filepath.Join(ws, ".obsidian/app.json"))
	require.NoError(t, err)
	assert.True(t, strings.Contains(string(sb), `"a":2`))
}
