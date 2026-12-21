package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"github.com/apimgr/scourli/src/common/requestid"
	"github.com/apimgr/scourli/src/common/version"
	"image"
	_ "image/jpeg"
	"image/png"
	"io"
	"log/slog"
	"math"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/draw"
	_ "golang.org/x/image/webp"

	"github.com/apimgr/scourli/src/common/closeutil"
	commonhttputil "github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/config"
	"github.com/go-chi/chi/v5"
)

const (
	brandingRemoteMaxBytes = 256 << 10
	brandingLocalMaxBytes  = 256 << 10
	brandingDataMaxBytes   = 256 << 10
	brandingCachedMaxBytes = 10 << 20
	brandingRefreshAfter   = 24 * time.Hour
)

var brandingAssetNamePattern = regexp.MustCompile(`^[a-f0-9]{64}(-[a-z0-9-]+)?\.(svg|png|ico|webp|jpg)$`)

type brandingAsset struct {
	path    string
	name    string
	version string
}

type brandingAssetStore struct {
	assetsDir       string
	legacyAssetsDir string
	cacheDir        string
	mu              sync.Mutex
	locks           map[string]*sync.Mutex
	retryAt         map[string]time.Time
	warned          map[string]bool
}

func newBrandingAssetStore(dataDir, configDir, cacheDir string) *brandingAssetStore {
	store := &brandingAssetStore{
		assetsDir:       filepath.Join(dataDir, "assets"),
		legacyAssetsDir: filepath.Join(configDir, "assets"),
		cacheDir:        filepath.Join(cacheDir, "branding"),
		locks:           make(map[string]*sync.Mutex),
		retryAt:         make(map[string]time.Time),
		warned:          make(map[string]bool),
	}
	if err := store.moveLegacyAssets(); err != nil {
		slog.Warn("legacy branding assets were not fully moved", "error", err)
	}
	return store
}

func (s *brandingAssetStore) moveLegacyAssets() error {
	if filepath.Clean(s.legacyAssetsDir) == filepath.Clean(s.assetsDir) {
		return nil
	}
	info, err := os.Stat(s.legacyAssetsDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect legacy branding assets: %w", err)
	}
	if !info.IsDir() {
		return fmt.Errorf("legacy branding assets path is not a directory")
	}
	if err := os.MkdirAll(s.assetsDir, 0o700); err != nil {
		return fmt.Errorf("create branding assets directory: %w", err)
	}
	if err := os.Chmod(s.assetsDir, 0o700); err != nil {
		return fmt.Errorf("secure branding assets directory: %w", err)
	}
	entries, err := os.ReadDir(s.legacyAssetsDir)
	if err != nil {
		return fmt.Errorf("read legacy branding assets: %w", err)
	}
	for _, entry := range entries {
		name := entry.Name()
		oldPath := filepath.Join(s.legacyAssetsDir, name)
		newPath := filepath.Join(s.assetsDir, name)
		oldInfo, err := os.Lstat(oldPath)
		if err != nil {
			return fmt.Errorf("inspect legacy branding asset %q: %w", name, err)
		}
		if !oldInfo.Mode().IsRegular() {
			slog.Warn("legacy branding asset kept for operator review", "file", name, "reason", "not a regular file")
			continue
		}
		if _, err := os.Lstat(newPath); err == nil {
			slog.Warn("legacy branding asset kept because the new asset already exists", "file", name)
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("inspect new branding asset %q: %w", name, err)
		}
		oldFile, err := os.Open(oldPath)
		if err != nil {
			return fmt.Errorf("open legacy branding asset %q: %w", name, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(oldFile, brandingLocalMaxBytes+1))
		closeErr := oldFile.Close()
		if readErr != nil || closeErr != nil {
			return fmt.Errorf("read legacy branding asset %q: %w", name, errors.Join(readErr, closeErr))
		}
		if len(data) == 0 || len(data) > brandingLocalMaxBytes {
			slog.Warn("legacy branding asset kept for operator review", "file", name, "reason", "empty or exceeds 256 KiB")
			continue
		}
		newFile, err := os.OpenFile(newPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return fmt.Errorf("create new branding asset %q: %w", name, err)
		}
		_, writeErr := newFile.Write(data)
		syncErr := newFile.Sync()
		closeErr = newFile.Close()
		if err := errors.Join(writeErr, syncErr, closeErr); err != nil {
			_ = os.Remove(newPath)
			return fmt.Errorf("write new branding asset %q: %w", name, err)
		}
		if err := os.Chmod(newPath, 0o600); err != nil {
			return fmt.Errorf("secure new branding asset %q: %w", name, err)
		}
		verified, err := os.ReadFile(newPath)
		if err != nil || !bytes.Equal(verified, data) {
			return fmt.Errorf("verify new branding asset %q: %w", name, errors.Join(err, errors.New("copied content differs")))
		}
		if err := os.Remove(oldPath); err != nil {
			return fmt.Errorf("remove moved legacy branding asset %q: %w", name, err)
		}
	}
	if err := os.Remove(s.legacyAssetsDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove empty legacy branding assets directory: %w", err)
	}
	return nil
}

func (s *brandingAssetStore) resolve(ctx context.Context, configKey, source, fallback string) string {
	resolved, _ := s.resolveVariants(ctx, configKey, source, fallback, "")
	return resolved
}

func (s *brandingAssetStore) resolveVariants(ctx context.Context, configKey, source, fallback, kind string) (string, map[string]string) {
	source = strings.TrimSpace(source)
	if source == "" {
		return fallback, nil
	}
	key := sha256.Sum256([]byte(source))
	keyHex := hex.EncodeToString(key[:])
	lock := s.keyLock(keyHex)
	lock.Lock()
	defer lock.Unlock()

	var asset brandingAsset
	var err error
	switch {
	case strings.HasPrefix(strings.ToLower(source), "data:"):
		asset, err = s.cacheDataURI(keyHex, source)
	case strings.HasPrefix(strings.ToLower(source), "https://"):
		asset, err = s.cacheRemote(ctx, keyHex, configKey, source)
	default:
		asset, err = s.cacheLocal(keyHex, source)
	}
	if err != nil {
		s.logFailureOnce(keyHex, configKey, err)
		return fallback, nil
	}
	original := brandingAssetURL(asset)
	if kind == "" {
		return original, nil
	}
	variants, err := s.scaledVariants(asset, keyHex, kind)
	if err != nil {
		s.logFailureOnce(keyHex+"-scale-"+kind, configKey, err)
		return fallback, nil
	}
	return original, variants
}

func brandingAssetURL(asset brandingAsset) string {
	return "/static/branding/" + asset.name + "?v=" + asset.version
}

func (s *brandingAssetStore) logFailureOnce(sourceKey, configKey string, err error) {
	s.mu.Lock()
	if s.warned[sourceKey] {
		s.mu.Unlock()
		return
	}
	s.warned[sourceKey] = true
	s.mu.Unlock()
	slog.Warn("branding image unavailable; using embedded default", "key", configKey, "err", err)
}

func (s *brandingAssetStore) keyLock(key string) *sync.Mutex {
	s.mu.Lock()
	defer s.mu.Unlock()
	lock := s.locks[key]
	if lock == nil {
		lock = &sync.Mutex{}
		s.locks[key] = lock
	}
	return lock
}

func (s *brandingAssetStore) cacheLocal(key, name string) (brandingAsset, error) {
	if filepath.Base(name) != name || strings.ContainsAny(name, `/\\`) || name == "." || name == ".." {
		return brandingAsset{}, fmt.Errorf("invalid asset filename")
	}
	ext := strings.ToLower(filepath.Ext(name))
	if !allowedBrandingExtension(ext) {
		return brandingAsset{}, fmt.Errorf("unsupported image extension")
	}
	if err := os.MkdirAll(s.assetsDir, 0o700); err != nil {
		return brandingAsset{}, fmt.Errorf("create branding assets directory: %w", err)
	}
	if err := os.Chmod(s.assetsDir, 0o700); err != nil {
		return brandingAsset{}, fmt.Errorf("secure branding assets directory: %w", err)
	}
	path := filepath.Join(s.assetsDir, name)
	info, err := os.Lstat(path)
	if err != nil {
		return brandingAsset{}, fmt.Errorf("stat branding asset: %w", err)
	}
	if !info.Mode().IsRegular() || info.Size() > brandingLocalMaxBytes {
		return brandingAsset{}, fmt.Errorf("branding asset must be a regular file no larger than 256 KiB")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		return brandingAsset{}, fmt.Errorf("secure branding asset: %w", err)
	}
	file, err := os.Open(path)
	if err != nil {
		return brandingAsset{}, fmt.Errorf("open branding asset: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(file, brandingLocalMaxBytes+1))
	closeErr := file.Close()
	if readErr != nil {
		return brandingAsset{}, fmt.Errorf("read branding asset: %w", readErr)
	}
	if closeErr != nil {
		return brandingAsset{}, fmt.Errorf("close branding asset: %w", closeErr)
	}
	if len(data) == 0 || len(data) > brandingLocalMaxBytes || !validBrandingImage(ext, data) {
		return brandingAsset{}, fmt.Errorf("branding asset content does not match its image type")
	}
	return s.writeCached(key+ext, data)
}

func (s *brandingAssetStore) cacheDataURI(key, value string) (brandingAsset, error) {
	comma := strings.IndexByte(value, ',')
	if comma < 0 {
		return brandingAsset{}, fmt.Errorf("invalid data URI")
	}
	header, payload := value[:comma], value[comma+1:]
	mediaType := strings.TrimPrefix(strings.ToLower(header), "data:")
	isBase64 := strings.HasSuffix(mediaType, ";base64")
	if isBase64 {
		mediaType = strings.TrimSuffix(mediaType, ";base64")
	}
	parsedType, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return brandingAsset{}, fmt.Errorf("invalid data URI image type")
	}
	mediaType = parsedType
	if mediaType == "image/gif" || mediaType == "image/vnd.microsoft.icon" {
		return brandingAsset{}, fmt.Errorf("unsupported data URI image type")
	}
	ext, ok := brandingExtension(mediaType)
	if !ok {
		return brandingAsset{}, fmt.Errorf("unsupported data URI image type")
	}
	if len(payload) > brandingDataMaxBytes*3 {
		return brandingAsset{}, fmt.Errorf("data URI image exceeds 256 KiB")
	}
	var data []byte
	if isBase64 {
		data, err = base64.StdEncoding.DecodeString(payload)
	} else {
		var decoded string
		decoded, err = url.PathUnescape(payload)
		data = []byte(decoded)
	}
	if err != nil || len(data) == 0 || len(data) > brandingDataMaxBytes || !validBrandingImage(ext, data) {
		return brandingAsset{}, fmt.Errorf("invalid or oversized data URI image")
	}
	return s.writeCached(key+ext, data)
}

func (s *brandingAssetStore) cacheRemote(ctx context.Context, key, configKey, rawURL string) (brandingAsset, error) {
	parsed, err := validateBrandingURL(rawURL)
	if err != nil {
		return brandingAsset{}, err
	}
	if err := os.MkdirAll(s.cacheDir, 0o700); err != nil {
		return brandingAsset{}, fmt.Errorf("create branding cache directory: %w", err)
	}
	if err := os.Chmod(s.cacheDir, 0o700); err != nil {
		return brandingAsset{}, fmt.Errorf("secure branding cache directory: %w", err)
	}
	if time.Now().Before(s.retryAt[key]) {
		if asset, ok := s.cachedByKey(key); ok {
			return asset, nil
		}
		return brandingAsset{}, fmt.Errorf("remote branding image retry is deferred after the last failure")
	}
	if asset, ok := s.cachedByKey(key); ok {
		if time.Since(assetModTime(asset.path)) < brandingRefreshAfter || time.Now().Before(s.retryAt[key]) {
			return asset, nil
		}
	}
	data, mediaType, err := fetchBrandingImage(ctx, parsed)
	if err != nil {
		s.retryAt[key] = time.Now().Add(time.Hour)
		if stale, ok := s.cachedByKey(key); ok {
			s.logFailureOnce(key, configKey, err)
			return stale, nil
		}
		return brandingAsset{}, err
	}
	delete(s.retryAt, key)
	ext, ok := brandingExtension(mediaType)
	if !ok {
		return brandingAsset{}, fmt.Errorf("unsupported remote image type")
	}
	asset, err := s.writeCached(key+ext, data)
	if err != nil {
		return brandingAsset{}, err
	}
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		slog.Warn("scan branding cache for stale image variants", "key", configKey, "err", err)
		return asset, nil
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == asset.name || !strings.HasPrefix(name, key+".") {
			continue
		}
		if removeErr := os.Remove(filepath.Join(s.cacheDir, name)); removeErr != nil && !os.IsNotExist(removeErr) {
			slog.Warn("remove stale branding image cache", "key", configKey, "err", removeErr)
		}
	}
	return asset, nil
}

func (s *brandingAssetStore) cachedByKey(key string) (brandingAsset, bool) {
	entries, err := os.ReadDir(s.cacheDir)
	if err != nil {
		return brandingAsset{}, false
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, key+".") && brandingAssetNamePattern.MatchString(name) && entry.Type().IsRegular() {
			path := filepath.Join(s.cacheDir, name)
			file, openErr := os.Open(path)
			if openErr != nil {
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(file, brandingRemoteMaxBytes+1))
			closeErr := file.Close()
			if readErr == nil && closeErr == nil && len(data) <= brandingRemoteMaxBytes {
				digest := sha256.Sum256(data)
				return brandingAsset{path: path, name: name, version: hex.EncodeToString(digest[:])}, true
			}
		}
	}
	return brandingAsset{}, false
}

func assetModTime(path string) time.Time {
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func (s *brandingAssetStore) writeCached(name string, data []byte) (brandingAsset, error) {
	if err := os.MkdirAll(s.cacheDir, 0o700); err != nil {
		return brandingAsset{}, fmt.Errorf("create branding cache directory: %w", err)
	}
	if err := os.Chmod(s.cacheDir, 0o700); err != nil {
		return brandingAsset{}, fmt.Errorf("secure branding cache directory: %w", err)
	}
	path := filepath.Join(s.cacheDir, name)
	temp, err := os.CreateTemp(s.cacheDir, ".branding-*")
	if err != nil {
		return brandingAsset{}, fmt.Errorf("create cached image: %w", err)
	}
	defer func() {
		if err := os.Remove(temp.Name()); err != nil && !os.IsNotExist(err) {
			slog.Debug("remove temporary branding image cache", "err", err)
		}
	}()
	if err := temp.Chmod(0o600); err != nil {
		return brandingAsset{}, errors.Join(fmt.Errorf("secure cached image: %w", err), closeTempFile(temp))
	}
	if _, err := temp.Write(data); err != nil {
		return brandingAsset{}, errors.Join(fmt.Errorf("write cached image: %w", err), closeTempFile(temp))
	}
	if err := temp.Sync(); err != nil {
		return brandingAsset{}, errors.Join(fmt.Errorf("sync cached image: %w", err), closeTempFile(temp))
	}
	if err := temp.Close(); err != nil {
		return brandingAsset{}, fmt.Errorf("close cached image: %w", err)
	}
	if err := os.Rename(temp.Name(), path); err != nil {
		return brandingAsset{}, fmt.Errorf("publish cached image: %w", err)
	}
	digest := sha256.Sum256(data)
	return brandingAsset{path: path, name: name, version: hex.EncodeToString(digest[:])}, nil
}

func (s *brandingAssetStore) scaledVariants(asset brandingAsset, sourceKey, kind string) (map[string]string, error) {
	var sizes map[string][2]int
	switch kind {
	case "logo":
		sizes = map[string][2]int{"200": {200, 0}, "50": {50, 0}}
	case "favicon":
		sizes = map[string][2]int{"16": {16, 16}, "32": {32, 32}, "48": {48, 48}, "180": {180, 180}, "192": {192, 192}, "512": {512, 512}}
	case "og":
		sizes = map[string][2]int{"1200x630": {1200, 630}}
	default:
		return nil, fmt.Errorf("unknown branding image variant set")
	}
	variants := make(map[string]string, len(sizes))
	if filepath.Ext(asset.name) == ".svg" || filepath.Ext(asset.name) == ".ico" {
		for name := range sizes {
			variants[name] = brandingAssetURL(asset)
		}
		return variants, nil
	}
	source, err := decodeBrandingImage(asset.path)
	if err != nil {
		return nil, err
	}
	for name, dimensions := range sizes {
		variantName := sourceKey + "-" + kind + "-" + name + "-" + asset.version[:16] + ".png"
		variantPath := filepath.Join(s.cacheDir, variantName)
		if info, statErr := os.Stat(variantPath); statErr == nil && info.Mode().IsRegular() && info.Size() <= brandingCachedMaxBytes {
			file, openErr := os.Open(variantPath)
			if openErr != nil {
				continue
			}
			data, readErr := io.ReadAll(io.LimitReader(file, brandingCachedMaxBytes+1))
			closeErr := file.Close()
			if readErr == nil && closeErr == nil && len(data) <= brandingCachedMaxBytes {
				digest := sha256.Sum256(data)
				variants[name] = brandingAssetURL(brandingAsset{path: variantPath, name: variantName, version: hex.EncodeToString(digest[:])})
				continue
			}
		}
		resized := resizeBrandingImage(source, dimensions[0], dimensions[1], kind == "og")
		var encoded bytes.Buffer
		if err := png.Encode(&encoded, resized); err != nil {
			return nil, fmt.Errorf("encode %s branding image variant: %w", name, err)
		}
		variant, err := s.writeCached(variantName, encoded.Bytes())
		if err != nil {
			return nil, fmt.Errorf("cache %s branding image variant: %w", name, err)
		}
		variants[name] = brandingAssetURL(variant)
	}
	return variants, nil
}

func decodeBrandingImage(path string) (image.Image, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open image for scaling: %w", err)
	}
	defer func() {
		if err := file.Close(); err != nil {
			slog.Debug("close branding image after decode", "err", err)
		}
	}()
	config, format, err := image.DecodeConfig(io.LimitReader(file, brandingRemoteMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("read image dimensions: %w", err)
	}
	if config.Width < 1 || config.Height < 1 || int64(config.Width)*int64(config.Height) > 16_000_000 {
		return nil, fmt.Errorf("branding image dimensions are invalid or exceed 16 megapixels")
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind image for scaling: %w", err)
	}
	decoded, decodedFormat, err := image.Decode(io.LimitReader(file, brandingRemoteMaxBytes))
	if err != nil {
		return nil, fmt.Errorf("decode branding image: %w", err)
	}
	if format != decodedFormat || decoded.Bounds().Dx() != config.Width || decoded.Bounds().Dy() != config.Height {
		return nil, fmt.Errorf("branding image dimensions changed while decoding")
	}
	return decoded, nil
}

func resizeBrandingImage(source image.Image, width, height int, crop bool) image.Image {
	sourceBounds := source.Bounds()
	sourceWidth, sourceHeight := sourceBounds.Dx(), sourceBounds.Dy()
	scaleX := float64(width) / float64(sourceWidth)
	if height == 0 {
		height = int(math.Round(float64(sourceHeight) * scaleX))
		if height < 1 {
			height = 1
		}
	} else {
		scaleY := float64(height) / float64(sourceHeight)
		if crop {
			scaleX = math.Max(scaleX, scaleY)
		} else {
			scaleX = math.Min(scaleX, scaleY)
		}
	}
	resizedWidth := int(math.Ceil(float64(sourceWidth) * scaleX))
	resizedHeight := int(math.Ceil(float64(sourceHeight) * scaleX))
	resized := image.NewRGBA(image.Rect(0, 0, resizedWidth, resizedHeight))
	draw.CatmullRom.Scale(resized, resized.Bounds(), source, sourceBounds, draw.Over, nil)
	if height == 0 {
		return resized
	}
	if crop {
		canvas := image.NewRGBA(image.Rect(0, 0, width, height))
		point := image.Pt((resizedWidth-width)/2, (resizedHeight-height)/2)
		draw.Draw(canvas, canvas.Bounds(), resized, point, draw.Src)
		return canvas
	}
	canvas := image.NewRGBA(image.Rect(0, 0, width, height))
	point := image.Pt((width-resizedWidth)/2, (height-resizedHeight)/2)
	draw.Draw(canvas, resized.Bounds().Add(point), resized, image.Point{}, draw.Over)
	return canvas
}

func closeTempFile(file *os.File) error {
	if err := file.Close(); err != nil {
		return fmt.Errorf("close temporary cached image: %w", err)
	}
	return nil
}

func allowedBrandingExtension(ext string) bool {
	switch ext {
	case ".svg", ".png", ".ico", ".webp", ".jpg":
		return true
	default:
		return false
	}
}

func brandingExtension(mediaType string) (string, bool) {
	mediaType, _, err := mime.ParseMediaType(mediaType)
	if err != nil {
		return "", false
	}
	switch strings.ToLower(mediaType) {
	case "image/png":
		return ".png", true
	case "image/jpeg":
		return ".jpg", true
	case "image/webp":
		return ".webp", true
	case "image/x-icon", "image/vnd.microsoft.icon":
		return ".ico", true
	case "image/svg+xml":
		return ".svg", true
	default:
		return "", false
	}
}

func validBrandingImage(ext string, data []byte) bool {
	if ext == ".svg" {
		trimmed := strings.TrimSpace(string(data))
		return strings.HasPrefix(trimmed, "<svg") || strings.HasPrefix(trimmed, "<?xml") && strings.Contains(trimmed, "<svg")
	}
	switch ext {
	case ".png":
		return len(data) >= 8 && string(data[:8]) == "\x89PNG\r\n\x1a\n"
	case ".jpg":
		return len(data) >= 3 && data[0] == 0xff && data[1] == 0xd8 && data[2] == 0xff
	case ".webp":
		return len(data) >= 12 && string(data[:4]) == "RIFF" && string(data[8:12]) == "WEBP"
	case ".ico":
		return len(data) >= 4 && data[0] == 0 && data[1] == 0 && data[2] == 1 && data[3] == 0
	default:
		return false
	}
}

func validateBrandingURL(rawURL string) (*url.URL, error) {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || !strings.EqualFold(parsed.Scheme, "https") || parsed.Host == "" || parsed.User != nil || parsed.Opaque != "" {
		return nil, fmt.Errorf("branding image URL must be an absolute HTTPS URL without credentials")
	}
	host := strings.ToLower(strings.TrimSuffix(parsed.Hostname(), "."))
	if host == "" || host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".localhost") {
		return nil, fmt.Errorf("branding image URL cannot use a local hostname")
	}
	if ip := net.ParseIP(host); ip != nil && !publicBrandingIP(ip) {
		return nil, fmt.Errorf("branding image URL cannot use a private or reserved IP")
	}
	return parsed, nil
}

func fetchBrandingImage(ctx context.Context, target *url.URL) ([]byte, string, error) {
	transport := &http.Transport{
		Proxy: nil,
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
			if err != nil {
				return nil, fmt.Errorf("resolve branding image host: %w", err)
			}
			var publicIP net.IP
			for _, candidate := range ips {
				ip := candidate.IP
				if ipv4 := ip.To4(); ipv4 != nil {
					ip = ipv4
				}
				if !publicBrandingIP(ip) {
					return nil, fmt.Errorf("branding image host resolves to a private or reserved IP")
				}
				if publicIP == nil {
					publicIP = ip
				}
			}
			if publicIP == nil {
				return nil, fmt.Errorf("branding image host has no usable IP")
			}
			dialer := &net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
			return dialer.DialContext(ctx, network, net.JoinHostPort(publicIP.String(), port))
		},
	}
	client := commonhttputil.RetryingClient(&http.Client{
		Transport: transport,
		Timeout:   30 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many branding image redirects")
			}
			if _, err := validateBrandingURL(req.URL.String()); err != nil {
				return fmt.Errorf("unsafe branding image redirect: %w", err)
			}
			return nil
		},
	})
	request, err := requestid.NewRequestWithContext(ctx, http.MethodGet, target.String(), nil)
	if err != nil {
		return nil, "", fmt.Errorf("create branding image request: %w", err)
	}
	request.Header.Set("User-Agent", version.ServerUserAgent())
	request.Header.Set("Accept", "image/png, image/jpeg, image/webp, image/x-icon")
	response, err := client.Do(request)
	if err != nil {
		return nil, "", fmt.Errorf("fetch branding image: %w", err)
	}
	defer func() {
		if err := response.Body.Close(); err != nil {
			slog.Debug("close remote branding image response", "err", err)
		}
	}()
	if response.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("branding image server returned HTTP %d", response.StatusCode)
	}
	mediaType, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil {
		return nil, "", fmt.Errorf("branding image has invalid content type")
	}
	mediaType = strings.ToLower(mediaType)
	if _, ok := brandingExtension(mediaType); !ok || mediaType == "image/svg+xml" {
		return nil, "", fmt.Errorf("remote branding image type is not allowed")
	}
	if response.ContentLength > brandingRemoteMaxBytes {
		return nil, "", fmt.Errorf("branding image exceeds 256 KiB")
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, brandingRemoteMaxBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("read branding image: %w", err)
	}
	if len(data) == 0 || len(data) > brandingRemoteMaxBytes {
		return nil, "", fmt.Errorf("branding image is empty or exceeds 256 KiB")
	}
	ext, _ := brandingExtension(mediaType)
	if !validBrandingImage(ext, data) {
		return nil, "", fmt.Errorf("branding image content does not match its content type")
	}
	return data, mediaType, nil
}

func publicBrandingIP(ip net.IP) bool {
	return ip != nil && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && !ip.IsLinkLocalUnicast() && !ip.IsLinkLocalMulticast() && !ip.IsUnspecified() && !ip.IsMulticast()
}

func (s *Server) handleBrandingAsset(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimSpace(chi.URLParam(r, "name"))
	if !brandingAssetNamePattern.MatchString(name) {
		http.NotFound(w, r)
		return
	}
	path := filepath.Join(config.GetCacheDir(), "branding", name)
	file, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer closeutil.Close(file)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > brandingCachedMaxBytes {
		http.NotFound(w, r)
		return
	}
	mediaType, ok := brandingContentType(filepath.Ext(name))
	if !ok {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, name, info.ModTime(), file)
}

func brandingContentType(ext string) (string, bool) {
	mediaType, ok := map[string]string{
		".svg": "image/svg+xml", ".png": "image/png", ".ico": "image/x-icon",
		".webp": "image/webp", ".jpg": "image/jpeg",
	}[ext]
	return mediaType, ok
}
