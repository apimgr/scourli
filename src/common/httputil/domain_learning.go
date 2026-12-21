package httputil

import (
	"log/slog"
	"net"
	"strings"
	"sync"
	"time"

	"github.com/apimgr/scourli/src/config"
	"golang.org/x/net/publicsuffix"
)

type domainObservation struct {
	host string
	base string
	at   time.Time
}

type domainLearningOptions struct {
	enabled     bool
	liveReload  bool
	minSamples  int
	window      time.Duration
	logChanges  bool
	development bool
}

var domainLearning = struct {
	sync.RWMutex
	options   domainLearningOptions
	items     []domainObservation
	lastHost  string
	lastProto string
}{options: domainLearningOptions{enabled: true, liveReload: true, minSamples: 3, window: 5 * time.Minute, logChanges: true}}

var domainLearningNow = time.Now

func resetDomainLearningState() {
	domainLearning.Lock()
	domainLearning.items = nil
	domainLearning.lastHost = ""
	domainLearning.lastProto = ""
	domainLearning.Unlock()
}

func configureDomainLearning(settings config.URLDetectionConfig, development bool) {
	window, err := time.ParseDuration(settings.SampleWindow)
	if err != nil || window <= 0 {
		window = 5 * time.Minute
	}
	minSamples := settings.MinSamples
	if minSamples < 1 {
		minSamples = 3
	}
	domainLearning.Lock()
	domainLearning.options = domainLearningOptions{
		enabled: settings.Learning, liveReload: settings.LiveReload, minSamples: minSamples, window: window,
		logChanges: settings.LogChanges, development: development,
	}
	cutoff := domainLearningNow().Add(-window)
	kept := domainLearning.items[:0]
	for _, item := range domainLearning.items {
		if !item.at.Before(cutoff) {
			kept = append(kept, item)
		}
	}
	domainLearning.items = kept
	domainLearning.Unlock()
}

func observeTrustedProxyDomain(host, proto string) {
	if _, _, valid := parseRequestHost(host); !valid {
		return
	}
	host, _, _ = parseRequestHost(host)
	if net.ParseIP(host) != nil {
		domainLearning.Lock()
		if domainLearning.options.enabled {
			domainLearning.lastHost = host
			domainLearning.lastProto = proto
		}
		domainLearning.Unlock()
		return
	}
	if !config.IsValidHost(host, learningDevelopmentMode(), config.ProjectName) {
		return
	}
	base := domainBase(host)
	if base == "" {
		return
	}
	now := domainLearningNow()
	domainLearning.Lock()
	defer domainLearning.Unlock()
	if !domainLearning.options.enabled {
		return
	}
	cutoff := now.Add(-domainLearning.options.window)
	kept := domainLearning.items[:0]
	for _, item := range domainLearning.items {
		if !item.at.Before(cutoff) {
			kept = append(kept, item)
		}
	}
	domainLearning.items = append(kept, domainObservation{host: host, base: base, at: now})
	if domainLearning.options.logChanges {
		if net.ParseIP(domainLearning.lastHost) != nil {
			slog.Info("trusted proxy domain detected after IP origin", "domain", host)
		} else if domainLearning.lastHost != "" && domainLearning.lastHost != host && domainBase(domainLearning.lastHost) != base {
			slog.Warn("conflicting trusted proxy domains observed; using most recent domain", "domain", host)
		} else if domainLearning.lastHost != "" && domainLearning.lastProto == "http" && proto == "https" {
			slog.Info("trusted proxy protocol upgraded", "proto", proto)
		} else if domainLearning.lastHost == "" {
			slog.Info("trusted proxy domain detected", "domain", host)
		} else if domainLearning.lastHost != host {
			slog.Info("trusted proxy domain changed", "domain", host)
		}
	}
	domainLearning.lastHost = host
	domainLearning.lastProto = proto
}

func domainObservationsSnapshot() (domainLearningOptions, []domainObservation) {
	domainLearning.Lock()
	cutoff := domainLearningNow().Add(-domainLearning.options.window)
	kept := domainLearning.items[:0]
	for _, item := range domainLearning.items {
		if !item.at.Before(cutoff) {
			kept = append(kept, item)
		}
	}
	domainLearning.items = kept
	options := domainLearning.options
	items := append([]domainObservation(nil), kept...)
	domainLearning.Unlock()
	return options, items
}

func learningDevelopmentMode() bool {
	domainLearning.RLock()
	defer domainLearning.RUnlock()
	return domainLearning.options.development
}

// GetBaseDomain returns the configured or learned eTLD+1 primary domain.
func GetBaseDomain() string {
	domains := config.GetAllDomains()
	if len(domains) > 0 {
		return domainBase(domains[0])
	}
	options, items := domainObservationsSnapshot()
	if !options.liveReload {
		return ""
	}
	primary, _ := learnedPrimary(items)
	return domainBase(primary)
}

// GetWildcardDomain returns a configured or inferred wildcard domain.
func GetWildcardDomain() string {
	domains := config.GetAllDomains()
	if len(domains) >= 2 {
		base := domainBase(domains[0])
		if base == "" {
			return ""
		}
		for _, domain := range domains[1:] {
			if domainBase(domain) != base {
				return ""
			}
		}
		return "*." + base
	}
	options, items := domainObservationsSnapshot()
	if !options.enabled || !options.liveReload {
		return ""
	}
	base, ready := inferredWildcard(items, options.minSamples)
	if !ready {
		return ""
	}
	if len(domains) == 1 && domainBase(domains[0]) != base {
		return ""
	}
	return "*." + base
}

func learnedHostAllowed(host string, domains []string) bool {
	if len(domains) > 1 {
		return false
	}
	wildcard := GetWildcardDomain()
	if wildcard == "" {
		return false
	}
	base := strings.TrimPrefix(wildcard, "*.")
	return host != base && strings.HasSuffix(host, "."+base)
}

func domainBase(host string) string {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	if net.ParseIP(host) != nil {
		return ""
	}
	base, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err == nil {
		return base
	}
	if strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".test") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".lan") {
		labels := strings.Split(host, ".")
		if len(labels) >= 2 {
			return strings.Join(labels[len(labels)-2:], ".")
		}
	}
	return ""
}

func learnedPrimary(items []domainObservation) (string, string) {
	latestBase := ""
	var latestBaseAt time.Time
	for _, item := range items {
		if item.at.After(latestBaseAt) || item.at.Equal(latestBaseAt) {
			latestBase = item.base
			latestBaseAt = item.at
		}
	}
	counts := make(map[string]int)
	latest := make(map[string]time.Time)
	for _, item := range items {
		if latestBase != "" && item.base != latestBase {
			continue
		}
		if item.host == "www."+item.base {
			continue
		}
		counts[item.host]++
		if item.at.After(latest[item.host]) {
			latest[item.host] = item.at
		}
	}
	if len(counts) == 0 {
		for _, item := range items {
			if latestBase != "" && item.base != latestBase {
				continue
			}
			counts[item.host]++
			if item.at.After(latest[item.host]) {
				latest[item.host] = item.at
			}
		}
	}
	primary := ""
	for _, item := range items {
		if latestBase != "" && item.base != latestBase {
			continue
		}
		if count := counts[item.host]; count > 0 && (primary == "" || count > counts[primary] || count == counts[primary] && !item.at.Before(latest[primary])) {
			primary = item.host
		}
	}
	return primary, latestBase
}

func inferredWildcard(items []domainObservation, minSamples int) (string, bool) {
	if len(items) < minSamples {
		return "", false
	}
	primary, base := learnedPrimary(items)
	if primary == "" || base == "" {
		return "", false
	}
	var distinct int
	seen := make(map[string]struct{})
	for _, item := range items {
		if item.base == base {
			if _, exists := seen[item.host]; !exists {
				seen[item.host] = struct{}{}
				distinct++
			}
		}
	}
	return base, distinct > 1
}
