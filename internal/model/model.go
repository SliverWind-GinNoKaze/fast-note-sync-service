package model

import (
	"gorm.io/gorm"
)

func AutoMigrate(db *gorm.DB, key string) error {
	if db == nil {
		return nil
	}
	switch key {

	case "AuthToken":
		return migrateTable(db, &AuthToken{})

	case "AuthTokenLog":
		return migrateTable(db, &AuthTokenLog{})

	case "BackupConfig":
		return migrateTable(db, &BackupConfig{})

	case "BackupHistory":
		return migrateTable(db, &BackupHistory{})

	case "File":
		return migrateTable(db, &File{})

	case "Folder":
		return migrateTable(db, &Folder{})

	case "GitSyncConfig":
		return migrateTable(db, &GitSyncConfig{})

	case "GitSyncHistory":
		return migrateTable(db, &GitSyncHistory{})

	case "Note":
		return migrateTable(db, &Note{})

	case "NoteHistory":
		return migrateTable(db, &NoteHistory{})

	case "NoteLink":
		return migrateTable(db, &NoteLink{})

	case "Setting":
		return migrateTable(db, &Setting{})

	case "SettingHistory":
		return migrateTable(db, &SettingHistory{})

	case "Storage":
		return migrateTable(db, &Storage{})

	case "SyncLog":
		return migrateTable(db, &SyncLog{})

	case "User":
		return migrateTable(db, &User{})

	case "UserOIDCIdentity":
		return migrateTable(db, &UserOIDCIdentity{})

	case "UserShare":
		return migrateTable(db, &UserShare{})

	case "Vault":
		return migrateTable(db, &Vault{})
	}
	return nil
}
