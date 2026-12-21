package security

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/common/retryhttp"
)

// PGPKeyLifetime is the key expiration required by AI.md PART 11.
const PGPKeyLifetime = 2 * 365 * 24 * time.Hour

// PGPOldKeyGracePeriod is how long a rotated-out key stays valid for
// decrypting in-flight reports, per AI.md PART 11 Rotate behavior.
const PGPOldKeyGracePeriod = 30 * 24 * time.Hour

// PGPDirName is the subdirectory of config_dir holding the keypair files.
const PGPDirName = "security"

// PGPPublicKeyFilename is the public key filename inside PGPDirName.
const PGPPublicKeyFilename = "pgp.pub.asc"

// PGPEncryptedPrivateKeyFilename is the encrypted private key filename
// inside PGPDirName.
const PGPEncryptedPrivateKeyFilename = "pgp.priv.asc.enc"

// PGPPublicKeyStagedFilename is the public key staging path used during atomic
// key rotation.
const PGPPublicKeyStagedFilename = "pgp.pub.asc.new"

// PGPEncryptedPrivateKeyStagedFilename is the private key staging path used
// during atomic key rotation.
const PGPEncryptedPrivateKeyStagedFilename = "pgp.priv.asc.enc.new"

// PGPRotationSignatureFilename stores the detached old-key signature for the
// new public key.
const PGPRotationSignatureFilename = "pgp.rotation.sig.asc"

// PGPRotationSignatureStagedFilename stores the signature before the database
// commit marker is written.
const PGPRotationSignatureStagedFilename = "pgp.rotation.sig.asc.new"

// PGPOldEncryptedPrivateKeyFilename stores the previous encrypted private key
// during the in-flight notification grace period.
const PGPOldEncryptedPrivateKeyFilename = "pgp.priv.old.asc.enc"

// PGPOldKeyExpiryFilename records when the retired private key can be removed.
const PGPOldKeyExpiryFilename = "pgp.old.expires"

// PGPOldKeyExpiryStagedFilename stages the retired-key expiry alongside the
// new key files.
const PGPOldKeyExpiryStagedFilename = "pgp.old.expires.new"

// PGPKeyserversStateFilename tracks per-keyserver publish state so a
// restore does not double-submit, per AI.md PART 11 Backup Integration.
const PGPKeyserversStateFilename = "keyservers.state"

// Keypair is a generated Ed25519 (signing) + Curve25519 (encryption) OpenPGP
// keypair along with the metadata AI.md PART 11 requires callers to persist
// in the {prefix}pgp_keypair DB table (never the keys themselves).
type Keypair struct {
	Key                 *openpgp.Entity
	Fingerprint         string
	CreatedAt           time.Time
	ExpiresAt           time.Time
	PublicKeyArmor      string
	EncryptedPrivateKey string
}

// GenerateKeypair generates a new Ed25519 signing + Curve25519 encryption
// OpenPGP keypair with identity "{appName} Security <{securityContact}>",
// per AI.md PART 11 GPG Keypair Management "Generate". The private key is
// locked (encrypted) with a passphrase derived from installationSecret
// before being armored, so EncryptedPrivateKey is safe to write to disk.
func GenerateKeypair(appName, securityContact, installationSecret string) (*Keypair, error) {
	if installationSecret == "" {
		return nil, fmt.Errorf("pgp: installation secret must not be empty")
	}

	identityName := fmt.Sprintf("%s Security", appName)
	lifetimeSeconds := uint32(PGPKeyLifetime / time.Second)
	key, err := openpgp.NewEntity(identityName, "", securityContact, &packet.Config{
		Algorithm:       packet.PubKeyAlgoEdDSA,
		Curve:           packet.Curve25519,
		KeyLifetimeSecs: lifetimeSeconds,
	})
	if err != nil {
		return nil, fmt.Errorf("pgp: generate keypair: %w", err)
	}

	return keypairFromKey(key, installationSecret)
}

func encodeEntity(entity *openpgp.Entity, private bool) (string, error) {
	var raw bytes.Buffer
	var err error
	if private {
		err = entity.SerializePrivateWithoutSigning(&raw, nil)
	} else {
		err = entity.Serialize(&raw)
	}
	if err != nil {
		return "", err
	}
	var armored bytes.Buffer
	armorType := openpgp.PublicKeyType
	if private {
		armorType = openpgp.PrivateKeyType
	}
	writer, err := armor.Encode(&armored, armorType, nil)
	if err != nil {
		return "", err
	}
	if _, err := writer.Write(raw.Bytes()); err != nil {
		_ = writer.Close()
		return "", err
	}
	if err := writer.Close(); err != nil {
		return "", err
	}
	return armored.String(), nil
}

// ArmorPrivateKey serializes an unlocked private-key entity as ASCII armor.
func ArmorPrivateKey(entity *openpgp.Entity) (string, error) {
	if entity == nil || entity.PrivateKey == nil {
		return "", fmt.Errorf("pgp: private key entity is incomplete")
	}
	return encodeEntity(entity, true)
}

func entityFromArmored(armored string) (*openpgp.Entity, error) {
	entities, err := openpgp.ReadArmoredKeyRing(strings.NewReader(armored))
	if err != nil {
		return nil, err
	}
	if len(entities) == 0 {
		return nil, fmt.Errorf("no OpenPGP entity found")
	}
	return entities[0], nil
}

func entityPrivateKeys(entity *openpgp.Entity) []*packet.PrivateKey {
	keys := make([]*packet.PrivateKey, 0, 1+len(entity.Subkeys))
	if entity.PrivateKey != nil {
		keys = append(keys, entity.PrivateKey)
	}
	for i := range entity.Subkeys {
		if entity.Subkeys[i].PrivateKey != nil {
			keys = append(keys, entity.Subkeys[i].PrivateKey)
		}
	}
	return keys
}

func cloneEntity(entity *openpgp.Entity) (*openpgp.Entity, error) {
	armored, err := encodeEntity(entity, true)
	if err != nil {
		return nil, err
	}
	return entityFromArmored(armored)
}

// keypairFromKey builds armored key material and metadata from an unlocked entity.
func keypairFromKey(key *openpgp.Entity, installationSecret string) (*Keypair, error) {
	if installationSecret == "" {
		return nil, fmt.Errorf("pgp: installation secret must not be empty")
	}
	if key == nil || key.PrimaryKey == nil || key.PrivateKey == nil {
		return nil, fmt.Errorf("pgp: private key entity is incomplete")
	}
	pubArmor, err := encodeEntity(key, false)
	if err != nil {
		return nil, fmt.Errorf("pgp: armor public key: %w", err)
	}
	locked, err := cloneEntity(key)
	if err != nil {
		return nil, fmt.Errorf("pgp: copy private key: %w", err)
	}
	if err := packet.EncryptPrivateKeys(entityPrivateKeys(locked), pgpDerivePassphrase(installationSecret), &packet.Config{}); err != nil {
		return nil, fmt.Errorf("pgp: lock private key: %w", err)
	}
	privArmor, err := encodeEntity(locked, true)
	if err != nil {
		return nil, fmt.Errorf("pgp: armor private key: %w", err)
	}

	created := key.PrimaryKey.CreationTime
	lifetime := PGPKeyLifetime
	if signature, _ := key.PrimarySelfSignature(); signature != nil && signature.KeyLifetimeSecs != nil {
		lifetime = time.Duration(*signature.KeyLifetimeSecs) * time.Second
	}
	return &Keypair{
		Key:                 key,
		Fingerprint:         strings.ToUpper(hex.EncodeToString(key.PrimaryKey.Fingerprint)),
		CreatedAt:           created,
		ExpiresAt:           created.Add(lifetime),
		PublicKeyArmor:      pubArmor,
		EncryptedPrivateKey: privArmor,
	}, nil
}

// pgpDerivePassphrase derives a fixed-length passphrase from the
// installation secret for locking/unlocking the private key at rest, per
// AI.md PART 11 "Private key is encrypted with a key derived from
// installation_secret".
func pgpDerivePassphrase(installationSecret string) []byte {
	sum := sha256.Sum256([]byte("pgp-private-key-passphrase:" + installationSecret))
	return sum[:]
}

// SavePublicKey writes the armored public key to
// {configDir}/security/pgp.pub.asc.
func SavePublicKey(configDir, pubArmor string) error {
	dir := filepath.Join(configDir, PGPDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pgp: create security dir: %w", err)
	}
	path := filepath.Join(dir, PGPPublicKeyFilename)
	if err := os.WriteFile(path, []byte(pubArmor), 0o644); err != nil {
		return fmt.Errorf("pgp: write public key: %w", err)
	}
	return nil
}

// SaveEncryptedPrivateKey writes the locked, armored private key to
// {configDir}/security/pgp.priv.asc.enc with mode 0600.
func SaveEncryptedPrivateKey(configDir, privArmor string) error {
	dir := filepath.Join(configDir, PGPDirName)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("pgp: create security dir: %w", err)
	}
	path := filepath.Join(dir, PGPEncryptedPrivateKeyFilename)
	if err := os.WriteFile(path, []byte(privArmor), 0o600); err != nil {
		return fmt.Errorf("pgp: write private key: %w", err)
	}
	return nil
}

// LoadPublicKey reads {configDir}/security/pgp.pub.asc.
func LoadPublicKey(configDir string) (string, error) {
	path := filepath.Join(configDir, PGPDirName, PGPPublicKeyFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// LoadEncryptedPrivateKey reads {configDir}/security/pgp.priv.asc.enc.
func LoadEncryptedPrivateKey(configDir string) (string, error) {
	path := filepath.Join(configDir, PGPDirName, PGPEncryptedPrivateKeyFilename)
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return string(data), nil
}

// UnlockPrivateKey parses the armored, locked private key and unlocks it
// with the passphrase derived from installationSecret.
func UnlockPrivateKey(privArmor, installationSecret string) (*openpgp.Entity, error) {
	if installationSecret == "" {
		return nil, fmt.Errorf("pgp: installation secret must not be empty")
	}
	entity, err := entityFromArmored(privArmor)
	if err != nil {
		return nil, fmt.Errorf("pgp: parse private key: %w", err)
	}
	if entity.PrivateKey == nil {
		return nil, fmt.Errorf("pgp: armored key does not contain a private key")
	}
	if err := packet.DecryptPrivateKeys(entityPrivateKeys(entity), pgpDerivePassphrase(installationSecret)); err != nil {
		return nil, fmt.Errorf("pgp: unlock private key: %w", err)
	}
	return entity, nil
}

// RelockPrivateKey re-encrypts an existing at-rest private key under a new
// installation_secret, leaving the keypair itself unchanged. Per AI.md PART 11
// "Secret Rotation": rotating installation_secret "re-encrypts the PGP private
// key". Returns the new locked, armored private key.
func RelockPrivateKey(privArmor, oldSecret, newSecret string) (string, error) {
	if newSecret == "" {
		return "", fmt.Errorf("pgp: installation secret must not be empty")
	}
	unlocked, err := UnlockPrivateKey(privArmor, oldSecret)
	if err != nil {
		return "", err
	}
	locked, err := cloneEntity(unlocked)
	if err != nil {
		return "", fmt.Errorf("pgp: copy private key: %w", err)
	}
	if err := packet.EncryptPrivateKeys(entityPrivateKeys(locked), pgpDerivePassphrase(newSecret), &packet.Config{}); err != nil {
		return "", fmt.Errorf("pgp: lock private key: %w", err)
	}
	armored, err := encodeEntity(locked, true)
	if err != nil {
		return "", fmt.Errorf("pgp: armor private key: %w", err)
	}
	return armored, nil
}

// KeyFingerprint returns the canonical uppercase OpenPGP v4 fingerprint.
func KeyFingerprint(pubArmor string) (string, error) {
	key, err := entityFromArmored(pubArmor)
	if err != nil {
		return "", fmt.Errorf("pgp: parse public key: %w", err)
	}
	return strings.ToUpper(hex.EncodeToString(key.PrimaryKey.Fingerprint)), nil
}

// IsKeypairExpired reports whether the keypair's configured lifetime from its
// creation time has passed.
func IsKeypairExpired(createdAt time.Time, now time.Time) bool {
	return now.After(createdAt.Add(PGPKeyLifetime))
}

// KeyserverPublishResult records the outcome of publishing to one keyserver.
type KeyserverPublishResult struct {
	Keyserver string
	Published bool
	Err       error
}

// KeyserverPublishError retains the HTTP status used by the durable retry
// policy: only transport errors, 429 and 5xx responses are retryable.
type KeyserverPublishError struct {
	StatusCode int
	Err        error
}

type KeyserverRetryState struct {
	Fingerprint string                         `json:"fingerprint"`
	Servers     map[string]KeyserverRetryEntry `json:"servers"`
}

type KeyserverRetryEntry struct {
	Attempts         int       `json:"attempts"`
	NextAttempt      time.Time `json:"next_attempt,omitempty"`
	PublishedAt      time.Time `json:"published_at,omitempty"`
	PermanentFailure bool      `json:"permanent_failure,omitempty"`
}

// PublishKeyserversOnce skips hosts that succeeded, failed permanently, or
// have a future durable retry time. Retryable failures use the PART11
// one-minute exponential schedule, capped at six hours and eight attempts.
func PublishKeyserversOnce(ctx context.Context, httpClient *http.Client, configDir, pubArmor string, keyservers []string, now time.Time) ([]KeyserverPublishResult, error) {
	fingerprint, err := KeyFingerprint(pubArmor)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(configDir, PGPDirName, PGPKeyserversStateFilename)
	state := KeyserverRetryState{Fingerprint: fingerprint, Servers: make(map[string]KeyserverRetryEntry)}
	if data, readErr := os.ReadFile(path); readErr == nil {
		var saved KeyserverRetryState
		if json.Unmarshal(data, &saved) == nil && saved.Fingerprint == fingerprint && saved.Servers != nil {
			state = saved
		}
	} else if !os.IsNotExist(readErr) {
		return nil, fmt.Errorf("read keyserver retry state: %w", readErr)
	}
	var due []string
	for _, host := range keyservers {
		entry := state.Servers[host]
		if !entry.PublishedAt.IsZero() || entry.PermanentFailure || (!entry.NextAttempt.IsZero() && now.Before(entry.NextAttempt)) || entry.Attempts >= 8 {
			continue
		}
		due = append(due, host)
	}
	results := PublishToKeyservers(ctx, httpClient, pubArmor, due)
	for _, result := range results {
		entry := state.Servers[result.Keyserver]
		if result.Published {
			entry.PublishedAt = now.UTC()
			entry.NextAttempt = time.Time{}
		} else {
			var publishErr *KeyserverPublishError
			if errors.As(result.Err, &publishErr) && !publishErr.Retryable() {
				entry.PermanentFailure = true
				entry.NextAttempt = time.Time{}
			} else {
				entry.Attempts++
				if entry.Attempts < 8 {
					delay := time.Minute * time.Duration(1<<min(entry.Attempts-1, 8))
					if delay > 6*time.Hour {
						delay = 6 * time.Hour
					}
					entry.NextAttempt = now.UTC().Add(delay)
				} else {
					entry.NextAttempt = time.Time{}
				}
			}
		}
		state.Servers[result.Keyserver] = entry
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return results, fmt.Errorf("create keyserver state directory: %w", err)
	}
	data, err := json.MarshalIndent(state, "", "  ")
	if err != nil {
		return results, err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return results, fmt.Errorf("write keyserver retry state: %w", err)
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return results, fmt.Errorf("replace keyserver retry state: %w", err)
	}
	return results, nil
}

func (e *KeyserverPublishError) Error() string { return e.Err.Error() }
func (e *KeyserverPublishError) Unwrap() error { return e.Err }
func (e *KeyserverPublishError) Retryable() bool {
	return e.StatusCode == 0 || e.StatusCode == http.StatusTooManyRequests || e.StatusCode >= 500
}

// PublishToKeyservers POSTs the armored public key to each keyserver's HTTP
// Keyserver Protocol (HKP) VKS submission endpoint, per AI.md PART 11
// "Publish to keyservers": https://keys.openpgp.org/vks/v1/upload style
// endpoints. Returns one result per keyserver; callers decide retry policy
// (spec: "Failures are logged + retried with exponential backoff").
func PublishToKeyservers(ctx context.Context, httpClient *http.Client, pubArmor string, keyservers []string) []KeyserverPublishResult {
	if httpClient == nil {
		httpClient = retryhttp.RetryingClient(http.DefaultClient)
	}

	results := make([]KeyserverPublishResult, 0, len(keyservers))
	for _, ks := range keyservers {
		err := publishToOneKeyserver(ctx, httpClient, ks, pubArmor)
		results = append(results, KeyserverPublishResult{
			Keyserver: ks,
			Published: err == nil,
			Err:       err,
		})
	}
	return results
}

// publishToOneKeyserver submits the armored public key to a single
// keyserver's VKS upload endpoint (the protocol used by keys.openpgp.org and
// compatible keyservers such as Ubuntu's SKS-successor infrastructure).
func publishToOneKeyserver(ctx context.Context, httpClient *http.Client, keyserver, pubArmor string) error {
	if !strings.Contains(keyserver, "://") {
		keyserver = "https://" + keyserver
	}
	base, err := url.Parse(keyserver)
	if err != nil {
		return &KeyserverPublishError{StatusCode: http.StatusBadRequest, Err: fmt.Errorf("pgp: invalid keyserver URL: %w", err)}
	}
	if base.Hostname() == "" || (base.Scheme != "http" && base.Scheme != "https") {
		return &KeyserverPublishError{StatusCode: http.StatusBadRequest, Err: fmt.Errorf("pgp: invalid keyserver URL")}
	}
	var body []byte
	var contentType string
	if strings.EqualFold(base.Hostname(), "keys.openpgp.org") {
		base.Path = "/vks/v1/upload"
		body, err = json.Marshal(map[string]string{"keytext": pubArmor})
		contentType = "application/json"
	} else {
		base.Path = "/pks/add"
		body = []byte(url.Values{"keytext": {pubArmor}}.Encode())
		contentType = "application/x-www-form-urlencoded"
	}
	if err != nil {
		return fmt.Errorf("pgp: encode keyserver request: %w", err)
	}
	req, err := requestid.NewRequestWithContext(ctx, http.MethodPost, base.String(), bytes.NewReader(body))
	if err != nil {
		return &KeyserverPublishError{StatusCode: http.StatusBadRequest, Err: fmt.Errorf("pgp: build request: %w", err)}
	}
	req.Header.Set("Content-Type", contentType)

	resp, err := httpClient.Do(req)
	if err != nil {
		return &KeyserverPublishError{Err: fmt.Errorf("pgp: publish to %s: %w", keyserver, err)}
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return &KeyserverPublishError{StatusCode: resp.StatusCode, Err: fmt.Errorf("pgp: keyserver %s returned %d: %s", keyserver, resp.StatusCode, string(body))}
	}
	if strings.EqualFold(base.Hostname(), "keys.openpgp.org") {
		var result struct {
			Fingerprint string `json:"key_fpr"`
			Status      string `json:"status"`
		}
		if err := json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&result); err != nil {
			return fmt.Errorf("pgp: decode keys.openpgp.org response: %w", err)
		}
		if result.Fingerprint == "" || result.Status == "" {
			return fmt.Errorf("pgp: keys.openpgp.org response is missing key_fpr or status")
		}
	}
	return nil
}

// DeleteKeypairFiles removes both key files from disk, per AI.md PART 11
// "Delete: Deletes both keys". Missing files are not an error.
func DeleteKeypairFiles(configDir string) error {
	dir := filepath.Join(configDir, PGPDirName)
	pub := filepath.Join(dir, PGPPublicKeyFilename)
	priv := filepath.Join(dir, PGPEncryptedPrivateKeyFilename)

	if err := os.Remove(pub); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("pgp: remove public key: %w", err)
	}
	if err := os.Remove(priv); err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("pgp: remove private key: %w", err)
	}
	return nil
}

// ImportPrivateKey parses an armored, unencrypted private key (e.g. read
// from an operator-supplied file per "--maintenance pgp import <file>"),
// verifies it is a usable private key, and re-locks it under
// installationSecret for storage, matching the same on-disk format
// GenerateKeypair produces.
func ImportPrivateKey(armored, appName, securityContact, installationSecret string) (*Keypair, error) {
	key, err := entityFromArmored(armored)
	if err != nil {
		return nil, fmt.Errorf("pgp: parse imported key: %w", err)
	}
	if key.PrivateKey == nil {
		return nil, fmt.Errorf("pgp: imported key is not a private key")
	}
	for _, privateKey := range entityPrivateKeys(key) {
		if privateKey.Encrypted {
			return nil, fmt.Errorf("pgp: imported private key is passphrase-protected; export it decrypted first")
		}
	}

	return keypairFromKey(key, installationSecret)
}

// IdentityMatches reports whether the imported key's identity (name/email
// user IDs) matches the project's expected "{appName} Security
// <{securityContact}>" identity, per AI.md PART 11 Import "Validates the
// key's identity matches the project's expected identity".
func IdentityMatches(key *openpgp.Entity, appName, securityContact string) bool {
	expectedName := fmt.Sprintf("%s Security", appName)
	expectedEmail := securityContact
	if key == nil {
		return false
	}
	for _, identity := range key.Identities {
		if identity.UserId != nil &&
			identity.UserId.Email == expectedEmail &&
			identity.UserId.Name == expectedName {
			return true
		}
	}
	return false
}

// FormatFingerprint renders a raw fingerprint's canonical hex form (upper
// case, matching GnuPG's convention) for display/logging purposes.
func FormatFingerprint(fp string) string {
	decoded, err := hex.DecodeString(fp)
	if err != nil {
		return fp
	}
	return strings.ToUpper(hex.EncodeToString(decoded))
}

// EncryptMessageToArmoredKey PGP-encrypts plaintext to the recipient whose
// ASCII-armored public key is given, returning an ASCII-armored PGP message.
// Used by the coordinated-disclosure pipeline (AI.md PART 11) to encrypt
// security-report bodies and notification emails to the maintainer's or a
// researcher's public key.
func EncryptMessageToArmoredKey(recipientPubKeyArmor string, plaintext []byte) (string, error) {
	recipientKey, err := entityFromArmored(recipientPubKeyArmor)
	if err != nil {
		return "", fmt.Errorf("parse recipient public key: %w", err)
	}
	var armored bytes.Buffer
	armorWriter, err := armor.Encode(&armored, "PGP MESSAGE", nil)
	if err != nil {
		return "", fmt.Errorf("armor encrypted message: %w", err)
	}
	writer, err := openpgp.Encrypt(armorWriter, []*openpgp.Entity{recipientKey}, nil, nil, nil)
	if err != nil {
		_ = armorWriter.Close()
		return "", fmt.Errorf("encrypt message: %w", err)
	}
	if _, err := writer.Write(plaintext); err != nil {
		_ = writer.Close()
		_ = armorWriter.Close()
		return "", fmt.Errorf("write encrypted message: %w", err)
	}
	if err := writer.Close(); err != nil {
		_ = armorWriter.Close()
		return "", fmt.Errorf("close encrypted message: %w", err)
	}
	if err := armorWriter.Close(); err != nil {
		return "", fmt.Errorf("close encrypted armor: %w", err)
	}
	return armored.String(), nil
}

// DecryptArmoredMessage decrypts an ASCII-armored PGP message using an
// already-unlocked private key (see UnlockPrivateKey), returning the
// plaintext bytes. Used to decrypt security-report bodies at read time.
func DecryptArmoredMessage(unlockedKey *openpgp.Entity, armoredMessage string) ([]byte, error) {
	if unlockedKey == nil || unlockedKey.PrivateKey == nil {
		return nil, fmt.Errorf("decrypt message: private key is required")
	}
	block, err := armor.Decode(strings.NewReader(armoredMessage))
	if err != nil {
		return nil, fmt.Errorf("parse armored message: %w", err)
	}
	if block.Type != "PGP MESSAGE" {
		return nil, fmt.Errorf("parse armored message: unexpected block type %q", block.Type)
	}
	message, err := openpgp.ReadMessage(block.Body, openpgp.EntityList{unlockedKey}, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("decrypt message: %w", err)
	}
	plaintext, err := io.ReadAll(message.UnverifiedBody)
	if err != nil {
		return nil, fmt.Errorf("decrypt message: %w", err)
	}
	return plaintext, nil
}

// SignDetached produces an armored detached signature over data using
// signingKey, per AI.md PART 11 GPG Keypair Management "Rotate" ("sign new
// pubkey with old key" so recipients can verify the rotation chain of
// custody). signingKey must already be unlocked (see UnlockPrivateKey).
func SignDetached(signingKey *openpgp.Entity, data []byte) (string, error) {
	if signingKey == nil || signingKey.PrivateKey == nil {
		return "", fmt.Errorf("sign detached: private key is required")
	}
	var armored bytes.Buffer
	if err := openpgp.ArmoredDetachSign(&armored, signingKey, bytes.NewReader(data), nil); err != nil {
		return "", fmt.Errorf("sign detached: %w", err)
	}
	return armored.String(), nil
}
