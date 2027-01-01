package server

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"image"
	imagecolor "image/color"
	"image/png"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/apimgr/scourli/src/common/qr"
	"github.com/apimgr/scourli/src/config"
	"github.com/go-chi/chi/v5"
)

func validBrandingPNG(t *testing.T) []byte {
	t.Helper()
	imageData := image.NewRGBA(image.Rect(0, 0, 1, 1))
	imageData.Set(0, 0, imagecolor.NRGBA{R: 0x33, G: 0x66, B: 0x99, A: 0xff})
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, imageData); err != nil {
		t.Fatalf("encode PNG fixture: %v", err)
	}
	return encoded.Bytes()
}

func TestAnswerSanitizerAllowsOnlyValidRasterDataImages(t *testing.T) {
	validPNG := "data:image/png;base64," + base64.StdEncoding.EncodeToString(validBrandingPNG(t))
	if got := sanitizeAnswerHTML(`<img src="` + validPNG + `" alt="QR">`); !strings.Contains(got, validPNG) {
		t.Fatalf("sanitizer removed a valid generated PNG image: %s", got)
	} else if !strings.Contains(got, `class="direct-content-image"`) {
		t.Fatalf("sanitizer did not add the responsive direct-content image class: %s", got)
	}
	for _, imageURL := range []string{
		"data:image/png;base64,AAAA",
		"data:image/svg+xml;base64,PHN2Zz48c2NyaXB0Lz48L3N2Zz4=",
	} {
		if got := sanitizeAnswerHTML(`<img src="` + imageURL + `" alt="unsafe">`); strings.Contains(got, "<img") {
			t.Errorf("sanitizer retained unsafe data image %q: %s", imageURL, got)
		}
	}
	content := sanitizeAnswerHTML(`<section class="world-clock"><nav class="man-toc" aria-label="Manual page contents"><a href="#description">Description</a></nav><audio class="audio-player" controls preload="none" aria-label="Pronunciation audio" src="/direct/audio?url=https%3A%2F%2Fexample.test%2Faudio.mp3"></audio></section>`)
	for _, required := range []string{`<section class="world-clock"`, `<nav class="man-toc"`, `aria-label="Manual page contents"`, `<audio class="audio-player" controls="" preload="none"`, `src="/direct/audio?url=`} {
		if !strings.Contains(content, required) {
			t.Errorf("sanitizer removed safe semantic answer content %q: %s", required, content)
		}
	}
	if strings.Contains(sanitizeAnswerHTML(`<audio src="https://example.test/audio.mp3" autoplay></audio>`), `src="https://example.test`) {
		t.Error("sanitizer retained a remote audio URL")
	}
}

func TestAnswerSanitizerAllowsCopyTargetWithoutCopyingSecretIntoMarkup(t *testing.T) {
	got := sanitizeAnswerHTML(`<code id="password-value" class="copy-value">fixture-password</code><button data-js-copy data-copy-target="password-value">Copy</button>`)
	if !strings.Contains(got, `data-copy-target="password-value"`) {
		t.Fatalf("sanitizer removed the safe copy target: %s", got)
	}
	if strings.Contains(got, `data-copy="fixture-password"`) {
		t.Fatal("sanitizer retained a secret in a data-copy attribute")
	}
}

func TestAnswerSanitizerAllowsOnlySafeGeneratedSVGDownloads(t *testing.T) {
	vector, err := qr.SVG("fixture", "M", "#000000", "#FFFFFF")
	if err != nil {
		t.Fatal(err)
	}
	dataURL := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString(vector)
	got := sanitizeAnswerHTML(`<a href="` + dataURL + `" download="qr.svg">Download SVG</a>`)
	if !strings.Contains(got, dataURL) {
		t.Fatal("sanitizer removed a generated safe SVG download")
	}
	unsafe := "data:image/svg+xml;base64," + base64.StdEncoding.EncodeToString([]byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>alert(1)</script></svg>`))
	if got := sanitizeAnswerHTML(`<a href="` + unsafe + `" download="bad.svg">Download</a>`); strings.Contains(got, unsafe) {
		t.Fatal("sanitizer retained an executable SVG data URL")
	}
}

func TestBrandingAssetStoreCachesConfiguredLocalImagePrivately(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	assetsDir := filepath.Join(dataDir, "assets")
	if err := os.MkdirAll(assetsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(assetsDir, "logo.png"), validBrandingPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}

	store := newBrandingAssetStore(dataDir, configDir, cacheDir)
	got, variants := store.resolveVariants(context.Background(), "branding.logo", "logo.png", "/default.svg", "logo")
	if !strings.HasPrefix(got, "/static/branding/") {
		t.Fatalf("resolved local asset = %q, want same-origin cache URL", got)
	}
	if variants["50"] == "" || variants["200"] == "" {
		t.Fatalf("logo variants = %v, want 50px and 200px versions", variants)
	}
	name := filepath.Base(strings.SplitN(got, "?", 2)[0])
	if !brandingAssetNamePattern.MatchString(name) {
		t.Fatalf("asset name = %q, want safe content-addressed name", name)
	}
	info, err := os.Stat(filepath.Join(cacheDir, "branding", name))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("cached image mode = %o, want 600", info.Mode().Perm())
	}
	if info, err := os.Stat(assetsDir); err != nil || info.Mode().Perm() != 0o700 {
		t.Errorf("assets directory mode/info = %v, %v; want 700", info, err)
	}
	if info, err := os.Stat(filepath.Join(assetsDir, "logo.png")); err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("configured branding asset mode/info = %v, %v; want 600", info, err)
	}
	name = filepath.Base(strings.SplitN(variants["50"], "?", 2)[0])
	if _, err := os.Stat(filepath.Join(cacheDir, "branding", name)); err != nil {
		t.Errorf("cached logo variant %q: %v", name, err)
	}
	keySum := sha256.Sum256([]byte("logo.png"))
	key := hex.EncodeToString(keySum[:])
	asset, ok := store.cachedByKey(key)
	if !ok {
		t.Fatal("cached source image not found for favicon and OG scaling")
	}
	favicons, err := store.scaledVariants(asset, key, "favicon")
	if err != nil {
		t.Fatal(err)
	}
	if len(favicons) != 6 {
		t.Fatalf("favicon variants = %v, want six sizes", favicons)
	}
	og, err := store.scaledVariants(asset, key, "og")
	if err != nil {
		t.Fatal(err)
	}
	ogPath := filepath.Join(cacheDir, "branding", filepath.Base(strings.SplitN(og["1200x630"], "?", 2)[0]))
	ogImage, err := decodeBrandingImage(ogPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := ogImage.Bounds().Size(); got.X != 1200 || got.Y != 630 {
		t.Errorf("OpenGraph image dimensions = %v, want 1200x630", got)
	}
}

func TestBrandingAssetStoreIgnoresConfigAssetsDirectory(t *testing.T) {
	root := t.TempDir()
	configDir := filepath.Join(root, "config")
	dataDir := filepath.Join(root, "data")
	cacheDir := filepath.Join(root, "cache")
	configAssetsDir := filepath.Join(configDir, "assets")
	if err := os.MkdirAll(configAssetsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(configAssetsDir, "logo.png"), validBrandingPNG(t), 0o600); err != nil {
		t.Fatal(err)
	}

	store := newBrandingAssetStore(dataDir, configDir, cacheDir)
	if got := store.resolve(context.Background(), "branding.logo", "logo.png", "/default.svg"); got != "/default.svg" {
		t.Fatalf("config-directory asset resolved to %q, want embedded fallback", got)
	}
	if _, err := os.Stat(filepath.Join(dataDir, "assets", "logo.png")); !os.IsNotExist(err) {
		t.Fatalf("config-directory asset appeared in the data asset directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(configAssetsDir, "logo.png")); err != nil {
		t.Fatalf("config-directory asset was changed or removed: %v", err)
	}
}

func TestBrandingAssetStoreRejectsUnsafeSourcesAndUsesFallback(t *testing.T) {
	store := newBrandingAssetStore(t.TempDir(), t.TempDir(), t.TempDir())
	for _, source := range []string{"../secret.png", "http://example.test/logo.png", "https://127.0.0.1/logo.png", "https://service.local/logo.png"} {
		t.Run(source, func(t *testing.T) {
			if got := store.resolve(context.Background(), "branding.logo", source, "/default.svg"); got != "/default.svg" {
				t.Errorf("resolve(%q) = %q, want embedded fallback", source, got)
			}
		})
	}
}

func TestBrandingAssetStoreCachesDataURI(t *testing.T) {
	root := t.TempDir()
	data := "data:image/png;base64," + base64.StdEncoding.EncodeToString(validBrandingPNG(t))
	store := newBrandingAssetStore(filepath.Join(root, "data"), filepath.Join(root, "config"), filepath.Join(root, "cache"))
	got := store.resolve(context.Background(), "branding.logo", data, "/default.svg")
	if !strings.HasPrefix(got, "/static/branding/") {
		t.Fatalf("resolved data URI = %q, want same-origin cache URL", got)
	}
}

func TestHandleBrandingAssetServesOnlyHashedAssets(t *testing.T) {
	root := t.TempDir()
	cacheDir := filepath.Join(root, "cache")
	config.SetCacheDirOverride(cacheDir)
	t.Cleanup(func() { config.SetCacheDirOverride("") })
	store := newBrandingAssetStore(filepath.Join(root, "data"), filepath.Join(root, "config"), cacheDir)
	asset, err := store.writeCached(strings.Repeat("a", 64)+".png", []byte("png bytes"))
	if err != nil {
		t.Fatal(err)
	}
	router := chi.NewRouter()
	router.MethodFunc("GET", "/static/branding/{name}", (&Server{}).handleBrandingAsset)
	router.MethodFunc("HEAD", "/static/branding/{name}", (&Server{}).handleBrandingAsset)
	request := httptest.NewRequest("GET", "/static/branding/"+asset.name, nil)
	response := httptest.NewRecorder()
	router.ServeHTTP(response, request)
	if response.Code != 200 || response.Header().Get("Content-Type") != "image/png" || response.Body.String() != "png bytes" {
		t.Fatalf("branding asset response = %d %q %q, want 200 image/png body", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}
	badRequest := httptest.NewRequest("GET", "/static/branding/not-a-hash.png", nil)
	badResponse := httptest.NewRecorder()
	router.ServeHTTP(badResponse, badRequest)
	if badResponse.Code != 404 {
		t.Errorf("unsafe branding path status = %d, want 404", badResponse.Code)
	}
}
