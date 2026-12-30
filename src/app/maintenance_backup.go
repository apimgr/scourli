package app

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/subtle"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/apimgr/scourli/src/backup"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/database"
	"github.com/apimgr/scourli/src/security"
)

func maintenanceBackupConfig(load func() (*config.ServerConfig, error)) (*config.ServerConfig, error) {
	cfg, err := load()
	if err != nil {
		return nil, fmt.Errorf("load configuration for backup: %w", err)
	}
	if cfg == nil {
		return nil, fmt.Errorf("load configuration for backup: initialization returned no configuration")
	}
	return cfg, nil
}

type maintenanceBackupOptions struct {
	Filename    string
	IncludeSSL  bool
	IncludeData bool
}

func parseMaintenanceBackupOptions(args []string) (maintenanceBackupOptions, error) {
	var options maintenanceBackupOptions
	for _, arg := range args {
		switch arg {
		case "--include-ssl":
			options.IncludeSSL = true
		case "--include-data":
			options.IncludeData = true
		default:
			if strings.HasPrefix(arg, "-") {
				return options, errors.New(serverCLITf("server_cli.maintenance.backup_unknown_option", "option", arg))
			}
			if options.Filename != "" {
				return options, errors.New(serverCLIText("server_cli.maintenance.backup_one_filename"))
			}
			options.Filename = arg
		}
	}
	return options, nil
}

func runMaintenanceBackupTest(filename string) error {
	cfg, err := config.InitializeServerConfig()
	if err != nil {
		return fmt.Errorf("load configuration: %w", err)
	}
	mgr := backup.NewManager()
	limits, err := backup.RestoreLimitsFromConfig(cfg.Server.Restore)
	if err != nil {
		return fmt.Errorf("resolve restore limits: %w", err)
	}
	mgr.SetRestoreLimits(limits)
	paths, err := maintenanceBackupTestTargets(mgr, config.GetBackupDir(), filename)
	if err != nil {
		return err
	}
	password, err := maintenanceBackupTestPassword(paths, backupPasswordFromEnvironment(), func() string {
		return readBackupPassword(serverCLIText("server_cli.maintenance.backup_test_password_prompt"))
	})
	if err != nil {
		return err
	}
	var failures []error
	for _, archive := range verifyMaintenanceBackupArchives(mgr, paths, password) {
		fmt.Println(filepath.Base(archive.Path))
		if archive.Err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", filepath.Base(archive.Path), archive.Err))
			continue
		}
		result := archive.Result
		if result == nil {
			failures = append(failures, fmt.Errorf("%s: %s", filepath.Base(archive.Path), serverCLIText("server_cli.maintenance.backup_test_no_results")))
			continue
		}
		checks := []struct {
			name string
			pass bool
		}{
			{serverCLIText("server_cli.maintenance.backup_check_file_exists"), result.FileExists},
			{serverCLIText("server_cli.maintenance.backup_check_size"), result.SizeValid},
			{serverCLIText("server_cli.maintenance.backup_check_manifest"), result.ManifestValid},
			{serverCLIText("server_cli.maintenance.backup_check_checksum"), result.ChecksumValid},
			{serverCLIText("server_cli.maintenance.backup_check_content"), result.ContentValid},
			{serverCLIText("server_cli.maintenance.backup_check_database"), result.DatabaseValid},
			{serverCLIText("server_cli.maintenance.backup_check_decryption"), result.DecryptValid},
			{serverCLIText("server_cli.maintenance.backup_check_incremental_base"), result.BaseValid},
		}
		for _, check := range checks {
			status := serverCLIText("server_cli.maintenance.backup_check_failed")
			if check.pass {
				status = serverCLIText("server_cli.maintenance.backup_check_ok")
			}
			fmt.Printf("  %s: %s\n", check.name, status)
		}
		if !result.AllPassed {
			failures = append(failures, fmt.Errorf("%s: %s: %s", filepath.Base(archive.Path), serverCLIText("server_cli.maintenance.backup_test_checks_failed"), strings.Join(result.Errors, "; ")))
			continue
		}
		pgpChecked, err := verifyBackupPGPKeypair(archive.Path, password)
		if err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", filepath.Base(archive.Path), err))
			continue
		}
		if pgpChecked {
			fmt.Println(serverCLIText("server_cli.maintenance.backup_check_pgp_keypair_ok"))
		} else {
			fmt.Println(serverCLIText("server_cli.maintenance.backup_check_pgp_keypair_missing"))
		}
	}
	return errors.Join(failures...)
}

type maintenanceBackupArchiveResult struct {
	Path   string
	Result *backup.VerificationResult
	Err    error
}

func verifyMaintenanceBackupArchives(mgr *backup.Manager, paths []string, password string) []maintenanceBackupArchiveResult {
	results := make([]maintenanceBackupArchiveResult, 0, len(paths))
	for _, path := range paths {
		mgr.SetPassword("")
		if backup.IsEncrypted(path) {
			mgr.SetPassword(password)
		}
		result, err := mgr.VerifyBackup(path)
		if err == nil && result == nil {
			err = errors.New(serverCLIText("server_cli.maintenance.backup_test_no_results"))
		}
		if err == nil && backup.IsEncrypted(path) && !result.DecryptValid {
			result.Errors = []string{"password_mismatch"}
		}
		results = append(results, maintenanceBackupArchiveResult{Path: path, Result: result, Err: err})
	}
	return results
}

func maintenanceBackupTestPassword(paths []string, environmentPassword string, prompt func() string) (string, error) {
	needsPassword := false
	for _, path := range paths {
		needsPassword = needsPassword || backup.IsEncrypted(path)
	}
	if !needsPassword {
		return "", nil
	}
	if environmentPassword != "" {
		return environmentPassword, nil
	}
	if prompt != nil {
		if password := prompt(); password != "" {
			return password, nil
		}
	}
	return "", errors.New(serverCLIText("server_cli.maintenance.backup_test_password_terminal_required"))
}

func maintenanceBackupTestTargets(mgr *backup.Manager, backupDir, filename string) ([]string, error) {
	directories := []string{backupDir}
	fallbackDir := filepath.Join(config.GetDataDir(), "backup")
	if filepath.Clean(fallbackDir) != filepath.Clean(backupDir) {
		directories = append(directories, fallbackDir)
	}
	if filename != "" {
		if filepath.IsAbs(filename) {
			return []string{filename}, nil
		}
		for _, directory := range directories {
			path := filepath.Join(directory, filename)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() {
				return []string{path}, nil
			} else if err != nil && !errors.Is(err, os.ErrNotExist) {
				return nil, fmt.Errorf("inspect backup test target %s: %w", filepath.Base(path), err)
			}
		}
		return []string{filepath.Join(backupDir, filename)}, nil
	}
	full, err := latestBackup(mgr)
	if err != nil {
		return nil, err
	}
	paths := []string{full}
	for _, slot := range []string{config.InternalName + "-daily", config.InternalName + "-hourly"} {
		for _, suffix := range []string{".tar.gz", ".tar.gz.enc"} {
			for _, directory := range directories {
				path := filepath.Join(directory, slot+suffix)
				info, statErr := os.Stat(path)
				if statErr == nil && info.Mode().IsRegular() {
					paths = append(paths, path)
				} else if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
					return nil, fmt.Errorf("inspect backup test target %s: %w", filepath.Base(path), statErr)
				}
			}
		}
	}
	return paths, nil
}

func backupPasswordFromEnvironment() string {
	return os.Getenv(strings.ToUpper(config.ProjectName) + "_BACKUP_PASSWORD")
}

func newScheduledBackupPasswordFromEnvironment() (string, bool) {
	return os.LookupEnv(strings.ToUpper(config.ProjectName) + "_BACKUP_PASSWORD_NEW")
}

func resolveScheduledBackupPassword(environmentPassword string, environmentSet bool, prompt, confirm func() string) (string, error) {
	if environmentSet {
		if environmentPassword == "" {
			return "", errors.New(serverCLIText("server_cli.maintenance.restore_password_required"))
		}
		return environmentPassword, nil
	}
	if prompt == nil || confirm == nil {
		return "", errors.New(serverCLIText("server_cli.maintenance.restore_password_required"))
	}
	password := prompt()
	if password == "" {
		return "", errors.New(serverCLIText("server_cli.maintenance.restore_password_required"))
	}
	if password != confirm() {
		return "", errors.New(serverCLIText("server_cli.maintenance.restore_new_password_mismatch"))
	}
	return password, nil
}

func prepareRestoredBackupPassword(configDir, password string) error {
	if password == "" {
		return errors.New(serverCLIText("server_cli.maintenance.restore_password_required"))
	}
	configPath := filepath.Join(configDir, "server.yml")
	cfg, err := config.LoadServerConfigFromFile(configPath)
	if err != nil {
		return fmt.Errorf("load restored configuration: %w", err)
	}
	cfg.Server.Backup.EncryptionPassword = password
	if err := cfg.SaveServerConfigToFile(configPath); err != nil {
		return fmt.Errorf("save restored scheduled-backup password: %w", err)
	}
	return nil
}

func latestBackup(mgr *backup.Manager) (string, error) {
	return mgr.NewestFullBackupPath()
}

func backupRestoreVersionMismatches(mgr *backup.Manager, path, currentVersion string) ([]string, error) {
	metadata, err := mgr.GetMetadata(path)
	if err != nil {
		return nil, fmt.Errorf("read backup application version: %w", err)
	}
	versions := []string{metadata.AppVersion}
	if metadata.Type == "incremental" {
		if metadata.BaseBackup == "" || filepath.Base(metadata.BaseBackup) != metadata.BaseBackup {
			return nil, errors.New("incremental backup has an invalid base filename")
		}
		baseMetadata, err := mgr.GetMetadata(filepath.Join(filepath.Dir(path), metadata.BaseBackup))
		if err != nil {
			return nil, fmt.Errorf("read base backup application version: %w", err)
		}
		versions = append(versions, baseMetadata.AppVersion)
	}
	mismatches := make([]string, 0, len(versions))
	for _, version := range versions {
		if version == "" || currentVersion == "" || version == currentVersion {
			continue
		}
		alreadyReported := false
		for _, previous := range mismatches {
			if previous == version {
				alreadyReported = true
				break
			}
		}
		if !alreadyReported {
			mismatches = append(mismatches, version)
		}
	}
	return mismatches, nil
}

func remoteRestoreKeyMaterialMismatches(ctx context.Context, liveDB *database.DB, liveSecrets []database.AppSecret, archivedSecretsJSON []byte, stagedConfigDir string) ([]string, error) {
	var archivedSecrets []database.AppSecret
	if err := json.Unmarshal(archivedSecretsJSON, &archivedSecrets); err != nil {
		return nil, fmt.Errorf("decode archived app secrets: %w", err)
	}
	archivedValues := make(map[string]string, len(archivedSecrets))
	for _, secret := range archivedSecrets {
		archivedValues[secret.Name] = secret.Value
	}
	liveValues := make(map[string]string, len(liveSecrets))
	for _, secret := range liveSecrets {
		liveValues[secret.Name] = secret.Value
	}
	mismatches := make([]string, 0, 2)
	if liveInstallationSecret := liveValues[database.SecretInstallation]; liveInstallationSecret != "" {
		archivedInstallationSecret := archivedValues[database.SecretInstallation]
		if archivedInstallationSecret == "" || subtle.ConstantTimeCompare([]byte(liveInstallationSecret), []byte(archivedInstallationSecret)) != 1 {
			mismatches = append(mismatches, "installation_secret")
		}
	}

	table := database.ServerTableName(liveDB, "pgp_keypair")
	var liveFingerprint string
	err := liveDB.QueryRow(ctx, fmt.Sprintf("SELECT fingerprint FROM %s WHERE revoked = 0 ORDER BY id DESC LIMIT 1", table)).Scan(&liveFingerprint)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read live PGP fingerprint: %w", err)
	}
	if liveFingerprint != "" {
		publicKeyPath := filepath.Join(stagedConfigDir, "security", security.PGPPublicKeyFilename)
		publicKey, readErr := os.ReadFile(publicKeyPath)
		if errors.Is(readErr, os.ErrNotExist) {
			mismatches = append(mismatches, "pgp.fingerprint")
		} else if readErr != nil {
			return nil, fmt.Errorf("read archived PGP public key: %w", readErr)
		} else {
			archivedFingerprint, fingerprintErr := security.KeyFingerprint(string(publicKey))
			if fingerprintErr != nil {
				return nil, fmt.Errorf("fingerprint archived PGP public key: %w", fingerprintErr)
			}
			if archivedFingerprint != liveFingerprint {
				mismatches = append(mismatches, "pgp.fingerprint")
			}
		}
	}
	return mismatches, nil
}

func verifyBackupPGPKeypair(backupPath, password string) (bool, error) {
	mgr := backup.NewManager()
	if password != "" {
		mgr.SetPassword(password)
	}
	metadata, err := mgr.GetMetadata(backupPath)
	if err != nil {
		return false, fmt.Errorf("read backup manifest for PGP key check: %w", err)
	}
	if metadata.Type == "incremental" {
		if metadata.BaseBackup == "" || filepath.Base(metadata.BaseBackup) != metadata.BaseBackup {
			return false, fmt.Errorf("incremental backup has an invalid base name")
		}
		backupPath = filepath.Join(filepath.Dir(backupPath), metadata.BaseBackup)
	}
	archive, err := readBackupArchive(backupPath, password)
	if err != nil {
		return false, fmt.Errorf("read backup contents for PGP key check: %w", err)
	}
	tempDir, err := config.EnsureTempDir()
	if err != nil {
		return false, fmt.Errorf("create private backup-test directory: %w", err)
	}
	extracted, err := extractBackupPGPFiles(archive, tempDir)
	if err != nil {
		return false, err
	}
	defer func() {
		for _, path := range []string{extracted.privateKey, extracted.publicKey, extracted.database} {
			if path != "" {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					slog.Warn("failed to remove backup test file", "path", path, "err", err)
				}
			}
		}
	}()
	if extracted.privateKey == "" && extracted.publicKey == "" {
		return false, nil
	}
	if extracted.privateKey == "" || extracted.publicKey == "" {
		return false, fmt.Errorf("backup contains an incomplete PGP keypair")
	}
	publicBytes, err := os.ReadFile(extracted.publicKey)
	if err != nil {
		return false, fmt.Errorf("read backed-up PGP public key: %w", err)
	}
	privateBytes, err := os.ReadFile(extracted.privateKey)
	if err != nil {
		return false, fmt.Errorf("read backed-up PGP private key: %w", err)
	}
	if extracted.database == "" {
		return false, fmt.Errorf("backup PGP keypair has no server database containing installation_secret")
	}
	db, err := sql.Open("sqlite", extracted.database+"?mode=ro&_pragma=query_only(1)")
	if err != nil {
		return false, fmt.Errorf("open backed-up server database: %w", err)
	}
	installationSecret, secretErr := readBackupInstallationSecret(context.Background(), db)
	closeErr := db.Close()
	if secretErr != nil {
		return false, fmt.Errorf("read installation_secret from backed-up server database: %w", secretErr)
	}
	if closeErr != nil {
		return false, fmt.Errorf("close backed-up server database: %w", closeErr)
	}
	privateKey, err := security.UnlockPrivateKey(string(privateBytes), installationSecret)
	if err != nil {
		return false, fmt.Errorf("decrypt backed-up PGP private key: %w", err)
	}
	publicFingerprint, err := security.KeyFingerprint(string(publicBytes))
	if err != nil {
		return false, fmt.Errorf("parse backed-up PGP public key: %w", err)
	}
	privateArmor, err := security.ArmorPrivateKey(privateKey)
	if err != nil {
		return false, fmt.Errorf("armor backed-up PGP private key: %w", err)
	}
	privateFingerprint, err := security.KeyFingerprint(privateArmor)
	if err != nil {
		return false, fmt.Errorf("parse backed-up PGP private key: %w", err)
	}
	if privateFingerprint != publicFingerprint {
		return false, fmt.Errorf("backed-up PGP public and private key fingerprints do not match")
	}
	return true, nil
}

func readBackupInstallationSecret(ctx context.Context, db *sql.DB) (string, error) {
	queryCtx, cancel := context.WithTimeout(ctx, database.TimeoutSimpleQuery)
	defer cancel()
	var installationSecret string
	err := db.QueryRowContext(queryCtx,
		"SELECT value FROM app_secrets WHERE name = ?", database.SecretInstallation,
	).Scan(&installationSecret)
	return installationSecret, err
}

func readBackupArchive(path, password string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	if backup.IsEncrypted(path) {
		return backup.DecryptBackup(data, password)
	}
	return data, nil
}

type extractedBackupPGPFiles struct {
	privateKey string
	publicKey  string
	database   string
}

func extractBackupPGPFiles(data []byte, tempDir string) (files extractedBackupPGPFiles, err error) {
	gzReader, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return files, fmt.Errorf("open backup archive: %w", err)
	}
	defer func() {
		if err := gzReader.Close(); err != nil {
			slog.Warn("failed to close backup test gzip reader", "error", err)
		}
	}()
	var created []string
	databaseRank := 0
	defer func() {
		if err != nil {
			for _, path := range created {
				if removeErr := os.Remove(path); removeErr != nil && !errors.Is(removeErr, os.ErrNotExist) {
					err = errors.Join(err, removeErr)
				}
			}
		}
	}()
	tarReader := tar.NewReader(gzReader)
	for {
		header, err := tarReader.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return files, fmt.Errorf("read backup archive: %w", err)
		}
		name := filepath.ToSlash(filepath.Clean(header.Name))
		kind, prefix := "", ""
		switch name {
		case "config/security/" + security.PGPEncryptedPrivateKeyFilename:
			kind, prefix = "private", config.InternalName+"-backup-pgp-private-"
		case "config/security/" + security.PGPPublicKeyFilename:
			kind, prefix = "public", config.InternalName+"-backup-pgp-public-"
		case "database/server.db":
			kind, prefix = "database", config.InternalName+"-backup-pgp-database-"
		default:
			if strings.HasPrefix(name, "data/") && filepath.Base(name) == "server.db" {
				kind, prefix = "database", config.InternalName+"-backup-pgp-database-"
			}
		}
		if kind == "" || header.Typeflag != tar.TypeReg {
			continue
		}
		file, createErr := os.CreateTemp(tempDir, prefix)
		if createErr != nil {
			return files, fmt.Errorf("create prefixed backup-test file: %w", createErr)
		}
		path := file.Name()
		created = append(created, path)
		if _, copyErr := io.Copy(file, tarReader); copyErr != nil {
			_ = file.Close()
			return files, fmt.Errorf("extract backup test file: %w", copyErr)
		}
		if closeErr := file.Close(); closeErr != nil {
			return files, fmt.Errorf("close extracted backup test file: %w", closeErr)
		}
		switch kind {
		case "private":
			if files.privateKey != "" {
				if removeErr := os.Remove(files.privateKey); removeErr != nil {
					return files, fmt.Errorf("replace extracted PGP private key: %w", removeErr)
				}
			}
			files.privateKey = path
		case "public":
			if files.publicKey != "" {
				if removeErr := os.Remove(files.publicKey); removeErr != nil {
					return files, fmt.Errorf("replace extracted PGP public key: %w", removeErr)
				}
			}
			files.publicKey = path
		case "database":
			rank := 1
			if strings.HasPrefix(name, "data/") {
				rank = 2
			}
			if rank >= databaseRank {
				if files.database != "" {
					if removeErr := os.Remove(files.database); removeErr != nil {
						return files, fmt.Errorf("replace extracted backup database: %w", removeErr)
					}
				}
				files.database = path
				databaseRank = rank
			} else if removeErr := os.Remove(path); removeErr != nil {
				return files, fmt.Errorf("remove unused extracted backup database: %w", removeErr)
			}
		}
	}
}
