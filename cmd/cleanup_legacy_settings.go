package cmd

import (
	"context"
	"encoding/json"
	"fmt"
	"os"

	internalApp "github.com/haierkeys/fast-note-sync-service/internal/app"
	"github.com/haierkeys/fast-note-sync-service/internal/dao"
	"github.com/haierkeys/fast-note-sync-service/pkg/fileurl"
	"github.com/haierkeys/fast-note-sync-service/pkg/logger"

	"github.com/spf13/cobra"
	"go.uber.org/zap"
)

func init() {
	var configPath string
	var patterns []string
	var vault string
	var backupPath string
	var dryRun bool
	var includeDeleted bool

	var cleanupCmd = &cobra.Command{
		Use:   "cleanup-legacy-settings --pattern <regex> [--pattern <regex>...] [--vault <name>] --backup <file>",
		Short: "Backup and remove legacy/excluded setting rows",
		Long: "One-off cleanup for setting rows left behind after client-side sync exclusions changed. " +
			"Use --dry-run first. A JSONL backup (including config content) is written before any deletion.",
		Run: func(cmd *cobra.Command, args []string) {
			if len(patterns) == 0 {
				bootstrapLogger.Error("at least one --pattern regex is required")
				os.Exit(1)
			}
			if configPath == "" {
				if fileurl.IsExist("config/config-dev.yaml") {
					configPath = "config/config-dev.yaml"
				} else if fileurl.IsExist("config.yaml") {
					configPath = "config.yaml"
				} else {
					configPath = "config/config.yaml"
				}
			}
			appConfig, configRealpath, err := internalApp.LoadConfig(configPath)
			if err != nil {
				bootstrapLogger.Error("failed to load config", zap.Error(err))
				os.Exit(1)
			}
			bootstrapLogger.Info("loading config", zap.String("path", configRealpath))

			lg, err := logger.NewLogger(logger.Config{
				Level:      appConfig.Log.Level,
				File:       appConfig.Log.File,
				Production: appConfig.Log.Production,
			})
			if err != nil {
				bootstrapLogger.Error("failed to init logger", zap.Error(err))
				os.Exit(1)
			}
			defer func() { _ = lg.Sync() }()

			dbConfig := appConfig.Database
			dbConfig.RunMode = appConfig.Server.RunMode
			userDbConfig := appConfig.UserDatabase
			userDbConfig.RunMode = appConfig.Server.RunMode
			db, err := dao.NewEngine(dbConfig, lg)
			if err != nil {
				bootstrapLogger.Error("failed to init database", zap.Error(err))
				os.Exit(1)
			}
			ctx := context.Background()
			daoObj := dao.New(db, ctx, dao.WithConfig(&dbConfig), dao.WithUserDatabaseConfig(&userDbConfig), dao.WithLogger(lg))

			result, err := daoObj.CleanupLegacySettings(ctx, dao.LegacySettingCleanupOptions{
				Patterns:       patterns,
				Vault:          vault,
				DryRun:         dryRun,
				BackupPath:     backupPath,
				IncludeDeleted: includeDeleted,
			})
			if err != nil {
				bootstrapLogger.Error("cleanup failed", zap.Error(err))
				os.Exit(1)
			}
			payload, _ := json.MarshalIndent(result, "", "  ")
			fmt.Println(string(payload))
			if result.DryRun {
				bootstrapLogger.Info("dry-run complete", zap.Int("matched", result.Matched))
			} else {
				bootstrapLogger.Info("cleanup complete",
					zap.Int("matched", result.Matched),
					zap.Int("deleted", result.Deleted),
					zap.String("backup", result.BackupFile))
			}
		},
	}

	rootCmd.AddCommand(cleanupCmd)
	fs := cleanupCmd.Flags()
	fs.StringVarP(&configPath, "config", "c", "", "config file path (default: config/config.yaml)")
	fs.StringArrayVar(&patterns, "pattern", nil, "regex matched against normalized setting path (repeatable)")
	fs.StringVar(&vault, "vault", "", "only clean rows belong to this vault name")
	fs.StringVar(&backupPath, "backup", "", "JSONL backup path required before deleting")
	fs.BoolVar(&dryRun, "dry-run", false, "report matches without writing or deleting")
	fs.BoolVar(&includeDeleted, "include-deleted", false, "also include delete tombstones")
}
