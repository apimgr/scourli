package server

import (
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/user"
	"strconv"
	"strings"
	"time"

	"github.com/apimgr/scourli/src/common/banner"
	"github.com/apimgr/scourli/src/common/display"
	localizedformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/httputil"
	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/common/netutil"
	"github.com/apimgr/scourli/src/config"
	"github.com/apimgr/scourli/src/mode"
	"golang.org/x/term"
)

// BannerInfo holds the server values shown by the shared startup banner.
type BannerInfo struct {
	AppName         string
	Language        string
	Version         string
	Mode            string
	Debug           bool
	HTTPPort        int
	HTTPSPort       int
	HTTPAddr        string
	HTTPSAddr       string
	TorAddr         string
	I2PAddr         string
	ListenAddr      string
	SetupToken      string
	StartupDatetime string
	SMTPAddress     string
	IsHTTPS         bool
	RunUser         string
	RunGroup        string
	GlobalIPv4      string
	GlobalIPv6      string
}

// ServerBannerInfo is the complete set of values rendered for a server start.
type ServerBannerInfo = BannerInfo

// PrintBanner writes the complete startup banner once after initialization.
func PrintBanner(info *BannerInfo) {
	if err := writeBanner(os.Stdout, info); err != nil {
		slog.Debug("failed to write startup banner", "error", err)
	}
}

// WriteBanner writes the complete banner to a caller-provided destination.
func WriteBanner(destination io.Writer, info *BannerInfo) error {
	return writeBanner(destination, info)
}

func writeBanner(destination io.Writer, info *BannerInfo) error {
	width := getTerminalWidth()
	tty := term.IsTerminal(int(os.Stdout.Fd()))
	termDumb := os.Getenv("TERM") == "dumb"
	emoji := display.IsEmojiOutputEnabled()
	plain := !tty || os.Getenv("NO_COLOR") != "" || termDumb || !emoji
	options := banner.BannerRenderOptions{
		Width: width, TTY: tty, Plain: plain, Color: display.IsColorOutputEnabled(),
		Emoji: emoji, TermDumb: termDumb,
	}
	return banner.Write(destination, serverBanner(info), options)
}

func getTerminalWidth() int {
	width, _, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil || width < 1 {
		return 80
	}
	return width
}

func serverBanner(info *BannerInfo) banner.Banner {
	if info == nil {
		info = &BannerInfo{}
	}
	appName := info.AppName
	if appName == "" {
		appName = "Scourli"
	}
	lang := info.Language
	if lang == "" {
		lang = "en"
	}
	t := func(key string) string { return i18n.T(lang, key) }
	mode := strings.ToLower(info.Mode)
	if mode == "" {
		mode = "production"
	}
	if info.Debug && !strings.Contains(mode, "[debugging]") {
		mode += " [debugging]"
	}
	modeIcon := "🔒"
	if mode == "development" || strings.HasPrefix(mode, "development ") {
		modeIcon = "🔧"
	} else if mode == "debug" || strings.HasPrefix(mode, "debug ") {
		modeIcon = "🐛"
	}
	lines := []banner.Line{
		{Icon: "🚀 📦", Plain: appName + ": " + info.Version},
		{Icon: modeIcon, Plain: t("cli.running_in_mode_label") + ": " + mode},
		{Icon: "👤", Plain: t("cli.banner_running_as_label") + ": " + strings.TrimSpace(info.RunUser+" "+info.RunGroup)},
	}
	for _, ip := range []string{info.GlobalIPv6, info.GlobalIPv4} {
		if ip == "" {
			continue
		}
		ports := []int{info.HTTPPort}
		if info.HTTPSPort > 0 && info.HTTPSPort != info.HTTPPort {
			ports = append(ports, info.HTTPSPort)
		}
		for _, port := range ports {
			if port > 0 {
				lines = append(lines, banner.Line{Icon: "📡", Plain: t("cli.banner_listening_label") + ": " + net.JoinHostPort(ip, strconv.Itoa(port))})
			}
		}
	}
	urls := make([]string, 0, 2)
	if info.HTTPAddr != "" {
		urls = append(urls, info.HTTPAddr)
	}
	if info.HTTPSAddr != "" {
		urls = append(urls, info.HTTPSAddr)
	}
	if info.TorAddr != "" {
		lines = append(lines, banner.Line{Icon: "🧅", Plain: info.TorAddr})
	}
	if info.I2PAddr != "" {
		lines = append(lines, banner.Line{Icon: "🔗", Plain: info.I2PAddr})
	}
	if info.SMTPAddress != "" {
		lines = append(lines, banner.Line{Icon: "📧", Plain: t("cli.banner_smtp_label") + ": " + info.SMTPAddress})
	}
	if info.SetupToken != "" {
		lines = append(lines, banner.Line{Icon: "🔑", Plain: t("cli.banner_admin_token_label") + ": " + info.SetupToken + " (" + t("cli.banner_shown_once") + ")", NoWrap: true})
	}
	for _, value := range urls {
		lines = append(lines, banner.Line{Icon: "🌐", Plain: value})
	}
	lines = append(lines, banner.Line{Icon: "✅", Plain: t("cli.banner_started_label") + " " + bannerStartupDatetime(info)})
	micro := appName + ": " + info.Version
	if len(urls) > 0 {
		micro += " " + urls[0]
	}
	return banner.Banner{AppName: appName, URLs: urls, Micro: micro, Groups: [][]banner.Line{lines}}
}

func formatBannerTimestamp(value time.Time) string {
	return localizedformat.FormatTimeInZone(value, "en", value.Location())
}

func bannerStartupDatetime(info *BannerInfo) string {
	if info != nil && info.StartupDatetime != "" {
		return info.StartupDatetime
	}
	zone := strings.TrimSpace(os.Getenv("TZ"))
	location := time.Local
	if location == nil {
		location = time.UTC
	}
	if zone != "" {
		if loaded, err := time.LoadLocation(zone); err == nil {
			location = loaded
		}
	}
	lang := "en"
	if info != nil && info.Language != "" {
		lang = info.Language
	}
	return localizedformat.FormatTimeInZone(time.Now(), lang, location)
}

// BuildBannerInfo gathers only values required by the startup banner.
func BuildBannerInfo(cfg *config.ServerConfig, torAddr string) *BannerInfo {
	appName := "Scourli"
	if cfg != nil && strings.TrimSpace(cfg.Branding.Title) != "" {
		appName = strings.TrimSpace(cfg.Branding.Title)
	}
	info := &BannerInfo{AppName: appName, Version: config.Version, Mode: "production", Debug: mode.IsDebugEnabled()}
	if cfg == nil {
		info.RunUser, info.RunGroup = effectiveIdentity()
		info.StartupDatetime = bannerStartupDatetime(info)
		return info
	}
	info.Language = cfg.Server.I18n.DefaultLanguage
	info.Mode = cfg.Server.Mode
	info.StartupDatetime = bannerStartupDatetime(info)
	info.RunUser, info.RunGroup = effectiveIdentity()
	port := cfg.Server.GetHTTPPort()
	httpsPort := cfg.Server.HTTPSPort
	httputil.ConfigureStartupURLResolverForPorts(cfg, port, httpsPort)
	host := getDisplayHost(cfg)
	if httpsPort == 0 {
		if cfg.Server.SSL.Enabled || port == 443 {
			info.HTTPSAddr = startupListenerDisplayURL(true)
			info.HTTPSPort = port
			info.IsHTTPS = true
		} else {
			info.HTTPAddr = startupListenerDisplayURL(false)
			info.HTTPPort = port
		}
	} else {
		if port > 0 {
			info.HTTPAddr = startupListenerDisplayURL(false)
			info.HTTPPort = port
		}
		info.HTTPSAddr = startupListenerDisplayURL(true)
		info.HTTPSPort = httpsPort
		info.IsHTTPS = true
	}
	listenPort := port
	if listenPort == 0 {
		listenPort = httpsPort
	}
	info.ListenAddr = resolvedListenAddress(host, listenPort)
	info.TorAddr = normalizeOverlayAddress(torAddr)
	publicIP.mu.RLock()
	info.GlobalIPv4, info.GlobalIPv6 = publicIP.ip, publicIP.ipv6
	publicIP.mu.RUnlock()
	return info
}

func effectiveIdentity() (string, string) {
	current, err := user.Current()
	if err != nil {
		return "unknown", ""
	}
	name := current.Username
	if name == "" {
		name = current.Uid
	}
	group := ""
	if current.Gid != "" {
		if resolved, lookupErr := user.LookupGroupId(current.Gid); lookupErr == nil && resolved.Name != "" {
			group = resolved.Name
		} else {
			group = current.Gid
		}
	}
	return name, group
}

func normalizeOverlayAddress(address string) string {
	address = strings.TrimSpace(address)
	if address == "" {
		return ""
	}
	return "http://" + strings.TrimPrefix(strings.TrimPrefix(address, "http://"), "https://")
}

func startupListenerDisplayURL(https bool) string {
	value, ok := httputil.BuildStartupURLForListener("", https)
	if !ok {
		return ""
	}
	return strings.TrimSuffix(value, "/")
}

func getDisplayHost(cfg *config.ServerConfig) string {
	if cfg == nil {
		return ""
	}
	resolvedURL, ok := httputil.BuildStartupURL("")
	if !ok {
		return ""
	}
	parsed, err := url.Parse(resolvedURL)
	if err != nil {
		return ""
	}
	return parsed.Hostname()
}

func resolvedListenAddress(host string, port int) string {
	if strings.TrimSpace(host) == "" {
		return ""
	}
	if port == 80 || port == 443 {
		return bracketIPv6(host)
	}
	return netutil.JoinHostPort(host, strconv.Itoa(port))
}

func bracketIPv6(host string) string {
	if ip := net.ParseIP(host); ip != nil && ip.To4() == nil {
		return "[" + host + "]"
	}
	return host
}

func bannerText(info *BannerInfo, key string) string {
	lang := "en"
	if info != nil && info.Language != "" {
		lang = info.Language
	}
	return i18n.T(lang, "cli."+key)
}

func bannerModeText(info *BannerInfo) string {
	if info == nil || info.Mode == "" {
		return "production"
	}
	return strings.ToLower(info.Mode)
}

func bannerModeIcon(value string) (string, string) {
	switch strings.ToLower(value) {
	case "production":
		return "🔒", "\033[32m"
	case "debug":
		return "🐛", "\033[31m"
	default:
		return "🔧", "\033[33m"
	}
}

func primaryURLHost(info *BannerInfo) string {
	if info == nil {
		return ""
	}
	if info.HTTPSAddr != "" {
		return info.HTTPSAddr
	}
	return info.HTTPAddr
}

func visibleLength(value string) int {
	visible := false
	count := 0
	for _, r := range value {
		if r == '\033' {
			visible = true
			continue
		}
		if visible {
			if r == 'm' {
				visible = false
			}
			continue
		}
		count++
	}
	return count
}

func renderBannerVariant(info *BannerInfo, width int, plain bool) {
	tty := term.IsTerminal(int(os.Stdout.Fd()))
	emoji := !plain && display.IsEmojiOutputEnabled()
	output := banner.Render(serverBanner(info), banner.BannerRenderOptions{
		Width: width, TTY: tty, Plain: plain || !tty, Emoji: emoji,
		Color: display.IsColorOutputEnabled(), TermDumb: os.Getenv("TERM") == "dumb",
	})
	_, _ = io.WriteString(os.Stdout, output)
}

func printBannerCompact(info *BannerInfo) { renderBannerVariant(info, 60, false) }
func printBannerMinimal(info *BannerInfo) { renderBannerVariant(info, 40, true) }
func printBannerMicro(info *BannerInfo)   { renderBannerVariant(info, 39, true) }
func printBannerPlain(info *BannerInfo)   { renderBannerVariant(info, 80, true) }
