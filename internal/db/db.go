package db

import (
	"fmt"
	"log"

	"github.com/kamilczarnecki/cloudbackup/internal/models"
	"gorm.io/driver/postgres"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func Init(databaseURL string) (*gorm.DB, error) {
	if databaseURL == "" {
		return nil, fmt.Errorf("database URL is required")
	}

	db, err := gorm.Open(postgres.Open(databaseURL), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Info),
	})
	if err != nil {
		return nil, fmt.Errorf("failed to connect to postgres: %w", err)
	}

	log.Println("Running database AutoMigrate...")
	if err := db.AutoMigrate(
		&models.User{},
		&models.Organization{},
		&models.OrgMember{},
		&models.CloudAccount{},
		&models.GitHubInstallation{},
		&models.GitHubInstallState{},
		&models.GitHubRepository{},
		&models.GitHubStorageDestination{},
		&models.GitHubBackupRun{},
		&models.GitHubRestoreRun{},
		&models.GitHubReadinessReport{},
	); err != nil {
		return nil, fmt.Errorf("failed to auto migrate tables: %w", err)
	}

	if err := reencryptCloudAccounts(db); err != nil {
		return nil, fmt.Errorf("failed to re-encrypt cloud account credentials: %w", err)
	}

	return db, nil
}

// reencryptCloudAccounts forces every CloudAccount row through
// secure.EncryptedString's Scan/Value round trip on every startup. This is
// what upgrades any pre-existing plaintext AccessKeyID/SecretKey values
// (from before credential encryption was introduced) to ciphertext, and is
// a harmless no-op for rows that are already encrypted (GORM/GCM simply
// re-encrypts with a fresh nonce). It avoids needing a one-off migration
// script or a "migrated" flag column.
func reencryptCloudAccounts(db *gorm.DB) error {
	var accounts []models.CloudAccount
	if err := db.Find(&accounts).Error; err != nil {
		return err
	}
	for i := range accounts {
		if err := db.Save(&accounts[i]).Error; err != nil {
			return fmt.Errorf("account %v: %w", accounts[i].ID, err)
		}
	}
	log.Printf("Re-encrypted credentials for %d cloud account(s)", len(accounts))
	return nil
}
