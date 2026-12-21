package security

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/apimgr/scourli/src/database"
)

// StagePGPRotation writes every rotation file before the database commit.
func StagePGPRotation(configDir string, keypair *Keypair, signature string, now time.Time) error {
	if keypair == nil || keypair.PublicKeyArmor == "" || keypair.EncryptedPrivateKey == "" || signature == "" {
		return fmt.Errorf("PGP rotation stage is incomplete")
	}
	dir := filepath.Join(configDir, PGPDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create PGP rotation directory: %w", err)
	}
	staged := []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{PGPPublicKeyStagedFilename, []byte(keypair.PublicKeyArmor), 0o644},
		{PGPEncryptedPrivateKeyStagedFilename, []byte(keypair.EncryptedPrivateKey), 0o600},
		{PGPRotationSignatureStagedFilename, []byte(signature), 0o644},
		{PGPOldKeyExpiryStagedFilename, []byte(now.UTC().Add(PGPOldKeyGracePeriod).Format(time.RFC3339)), 0o600},
	}
	for _, item := range staged {
		if _, err := os.Stat(filepath.Join(dir, item.name)); err == nil {
			return fmt.Errorf("staged PGP rotation file %s already exists", item.name)
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect staged PGP rotation file %s: %w", item.name, err)
		}
	}
	var created []string
	for _, item := range staged {
		path := filepath.Join(dir, item.name)
		if err := writeSyncedFile(path, item.data, item.mode); err != nil {
			var cleanupErr error
			for _, createdPath := range created {
				if removeErr := os.Remove(createdPath); removeErr != nil && !os.IsNotExist(removeErr) {
					cleanupErr = errors.Join(cleanupErr, removeErr)
				}
			}
			return errors.Join(fmt.Errorf("stage PGP rotation file %s: %w", item.name, err), cleanupErr)
		}
		created = append(created, path)
	}
	return syncDirectory(dir)
}

// DiscardPGPRotation removes only files that have not been promoted to active
// key paths.
func DiscardPGPRotation(configDir string) error {
	dir := filepath.Join(configDir, PGPDirName)
	var errs []error
	for _, name := range []string{PGPPublicKeyStagedFilename, PGPEncryptedPrivateKeyStagedFilename, PGPRotationSignatureStagedFilename, PGPOldKeyExpiryStagedFilename} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("remove staged PGP rotation file %s: %w", name, err))
		}
	}
	return errors.Join(errs...)
}

// CheckPGPRotationFiles verifies that the active and retained-key paths are
// inspectable before entering the database commit point. A second rotation is
// allowed to replace the retained key after the new key has committed.
func CheckPGPRotationFiles(configDir string) error {
	dir := filepath.Join(configDir, PGPDirName)
	for _, name := range []string{PGPOldEncryptedPrivateKeyFilename, PGPEncryptedPrivateKeyFilename} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("inspect PGP private key %s: %w", name, err)
		}
	}
	return nil
}

// FinalizePGPRotation promotes staged keys after the database fingerprint has
// committed. It is safe to call again after an interrupted promotion.
func FinalizePGPRotation(configDir, expectedFingerprint string) error {
	dir := filepath.Join(configDir, PGPDirName)
	stagedPrivate := filepath.Join(dir, PGPEncryptedPrivateKeyStagedFilename)
	oldPrivate := filepath.Join(dir, PGPOldEncryptedPrivateKeyFilename)
	activePrivate := filepath.Join(dir, PGPEncryptedPrivateKeyFilename)
	previousOld := filepath.Join(dir, ".pgp.priv.old.asc.enc.replaced")
	if _, stagedErr := os.Stat(stagedPrivate); stagedErr != nil && !os.IsNotExist(stagedErr) {
		return fmt.Errorf("inspect staged PGP private key: %w", stagedErr)
	}
	activePublic := filepath.Join(dir, PGPPublicKeyFilename)
	stagedPublic := filepath.Join(dir, PGPPublicKeyStagedFilename)
	public, err := os.ReadFile(stagedPublic)
	if os.IsNotExist(err) {
		public, err = os.ReadFile(activePublic)
	}
	if err != nil {
		return fmt.Errorf("read PGP rotation public key: %w", err)
	}
	fingerprint, err := KeyFingerprint(string(public))
	if err != nil {
		return fmt.Errorf("fingerprint PGP rotation public key: %w", err)
	}
	if fingerprint != expectedFingerprint {
		return fmt.Errorf("staged PGP fingerprint %s does not match committed fingerprint %s", fingerprint, expectedFingerprint)
	}
	if _, err := os.Stat(stagedPublic); err == nil {
		if err := os.Remove(activePublic); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove previous PGP public key before promotion: %w", err)
		}
		if err := os.Rename(stagedPublic, activePublic); err != nil {
			return fmt.Errorf("promote staged PGP public key: %w", err)
		}
	}

	if _, err := os.Stat(stagedPrivate); err == nil {
		_, oldErr := os.Stat(oldPrivate)
		_, backupErr := os.Stat(previousOld)
		_, activeErr := os.Stat(activePrivate)
		_, stagedErr := os.Stat(stagedPrivate)
		if backupErr != nil && !os.IsNotExist(backupErr) {
			return fmt.Errorf("inspect previously retained PGP private key: %w", backupErr)
		}
		if oldErr != nil && !os.IsNotExist(oldErr) {
			return fmt.Errorf("inspect retained PGP private key: %w", oldErr)
		}
		if activeErr != nil && !os.IsNotExist(activeErr) {
			return fmt.Errorf("inspect active PGP private key: %w", activeErr)
		}
		if stagedErr != nil && !os.IsNotExist(stagedErr) {
			return fmt.Errorf("inspect staged PGP private key: %w", stagedErr)
		}
		if !os.IsNotExist(backupErr) {
			// A previous attempt moved the old retained key aside. Resume the
			// committed rotation without losing the key currently being retired.
			if os.IsNotExist(oldErr) && !os.IsNotExist(activeErr) {
				if err := os.Rename(activePrivate, oldPrivate); err != nil {
					return fmt.Errorf("archive active PGP private key: %w", err)
				}
			} else if !os.IsNotExist(oldErr) && os.IsNotExist(activeErr) {
				// The active key has already moved to the retention path.
			} else if !os.IsNotExist(oldErr) && !os.IsNotExist(activeErr) && os.IsNotExist(stagedErr) {
				if err := os.Remove(previousOld); err != nil {
					return fmt.Errorf("remove superseded retained PGP private key: %w", err)
				}
			} else {
				return fmt.Errorf("inconsistent PGP private-key rotation files")
			}
		} else if !os.IsNotExist(oldErr) && !os.IsNotExist(activeErr) {
			if err := os.Rename(oldPrivate, previousOld); err != nil {
				return fmt.Errorf("stage superseded retained PGP private key: %w", err)
			}
			if err := syncDirectory(dir); err != nil {
				return fmt.Errorf("sync staged retained PGP private key: %w", err)
			}
		}
		if _, oldErr = os.Stat(oldPrivate); os.IsNotExist(oldErr) {
			if _, activeErr = os.Stat(activePrivate); activeErr == nil {
				if err := os.Rename(activePrivate, oldPrivate); err != nil {
					return fmt.Errorf("archive active PGP private key: %w", err)
				}
			} else if !os.IsNotExist(activeErr) {
				return fmt.Errorf("inspect active PGP private key: %w", activeErr)
			}
		}
		if err := os.Rename(stagedPrivate, activePrivate); err != nil {
			return fmt.Errorf("promote staged PGP private key: %w", err)
		}
		if err := os.Remove(previousOld); err != nil && !os.IsNotExist(err) {
			return fmt.Errorf("remove superseded retained PGP private key: %w", err)
		}
	} else if _, err := os.Stat(previousOld); err == nil {
		// The key promotion completed before interruption; discard only the
		// superseded grace-period key left behind by that completed rotation.
		if err := os.Remove(previousOld); err != nil {
			return fmt.Errorf("remove superseded retained PGP private key: %w", err)
		}
	}

	for _, pair := range [][2]string{
		{PGPRotationSignatureStagedFilename, PGPRotationSignatureFilename},
		{PGPOldKeyExpiryStagedFilename, PGPOldKeyExpiryFilename},
	} {
		staged := filepath.Join(dir, pair[0])
		if _, err := os.Stat(staged); err == nil {
			target := filepath.Join(dir, pair[1])
			if err := os.Remove(target); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("remove prior PGP rotation file %s: %w", pair[1], err)
			}
			if err := os.Rename(staged, target); err != nil {
				return fmt.Errorf("promote PGP rotation file %s: %w", pair[0], err)
			}
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect staged PGP rotation file %s: %w", pair[0], err)
		}
	}
	return syncDirectory(dir)
}

// RecoverPGPRotation completes a committed staged rotation or discards a
// pre-commit stage before the server accepts security reports.
func RecoverPGPRotation(configDir string, db *database.DB) error {
	dir := filepath.Join(configDir, PGPDirName)
	staged := false
	for _, name := range []string{PGPPublicKeyStagedFilename, PGPEncryptedPrivateKeyStagedFilename, PGPRotationSignatureStagedFilename, PGPOldKeyExpiryStagedFilename} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			staged = true
		} else if !os.IsNotExist(err) {
			return fmt.Errorf("inspect staged PGP rotation file %s: %w", name, err)
		}
	}
	if !staged {
		return nil
	}
	publicPath := filepath.Join(dir, PGPPublicKeyStagedFilename)
	public, err := os.ReadFile(publicPath)
	if os.IsNotExist(err) {
		public, err = os.ReadFile(filepath.Join(dir, PGPPublicKeyFilename))
	}
	if err != nil {
		return fmt.Errorf("read candidate PGP rotation public key: %w", err)
	}
	fingerprint, err := KeyFingerprint(string(public))
	if err != nil {
		return fmt.Errorf("fingerprint candidate PGP rotation public key: %w", err)
	}
	table := database.ServerTableName(db, "pgp_keypair")
	var committed string
	queryErr := db.QueryRow(context.Background(), fmt.Sprintf("SELECT fingerprint FROM %s WHERE revoked = 0 ORDER BY id DESC LIMIT 1", table)).Scan(&committed)
	if queryErr != nil && !errors.Is(queryErr, sql.ErrNoRows) {
		return fmt.Errorf("read committed PGP rotation fingerprint: %w", queryErr)
	}
	if queryErr == nil && committed == fingerprint {
		return FinalizePGPRotation(configDir, fingerprint)
	}
	return DiscardPGPRotation(configDir)
}

func writeSyncedFile(path string, data []byte, mode os.FileMode) (err error) {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, file.Close()) }()
	if _, err = file.Write(data); err != nil {
		return err
	}
	return file.Sync()
}

func syncDirectory(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	dir, err := os.Open(path)
	if err != nil {
		return err
	}
	if err := dir.Sync(); err != nil {
		return errors.Join(err, dir.Close())
	}
	return dir.Close()
}
