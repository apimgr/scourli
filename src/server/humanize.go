package server

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	commonformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/i18n"
)

func formatLocalizedDuration(value time.Duration, lang string, manager *i18n.Manager) string {
	manager = localizedManager(manager)
	if manager == nil {
		return commonformat.Duration(value, lang, nil)
	}
	return commonformat.Duration(value, lang, manager.PluralTranslator(lang))
}

func formatLocalizedSeconds(seconds float64, lang string, manager *i18n.Manager) string {
	if seconds < 0 {
		seconds = 0
	}
	return formatLocalizedDuration(time.Duration(seconds*float64(time.Second)), lang, manager)
}

func formatLocalizedHealthDuration(value, lang string, manager *i18n.Manager) string {
	manager = localizedManager(manager)
	if manager == nil {
		return commonformat.Duration(0, lang, nil)
	}
	var total time.Duration
	for _, part := range strings.Fields(value) {
		if len(part) < 2 {
			return commonformat.Duration(0, lang, manager.PluralTranslator(lang))
		}
		amount, err := strconv.ParseInt(part[:len(part)-1], 10, 64)
		if err != nil || amount < 0 {
			return commonformat.Duration(0, lang, manager.PluralTranslator(lang))
		}
		var unit time.Duration
		switch part[len(part)-1] {
		case 'd':
			unit = 24 * time.Hour
		case 'h':
			unit = time.Hour
		case 'm':
			unit = time.Minute
		case 's':
			unit = time.Second
		default:
			return commonformat.Duration(0, lang, manager.PluralTranslator(lang))
		}
		if amount > int64((time.Duration(1<<63-1)-total)/unit) {
			return commonformat.Duration(0, lang, manager.PluralTranslator(lang))
		}
		total += time.Duration(amount) * unit
	}
	return commonformat.Duration(total, lang, manager.PluralTranslator(lang))
}

func formatLocalizedSize(bytes int64, lang string, manager *i18n.Manager) string {
	if bytes < 0 {
		return ""
	}
	return formatLocalizedUnsignedSize(uint64(bytes), lang, manager)
}

func formatLocalizedUnsignedSize(bytes uint64, lang string, manager *i18n.Manager) string {
	manager = localizedManager(manager)
	if manager == nil {
		return commonformat.Size(bytes, lang, nil)
	}
	return commonformat.Size(bytes, lang, manager.PluralTranslator(lang))
}

func formatLocalizedCount(value interface{}, lang string) string {
	var count int64
	switch number := value.(type) {
	case int:
		count = int64(number)
	case int64:
		count = number
	case uint64:
		count = int64(number)
	case float64:
		count = int64(number)
	default:
		return fmt.Sprint(value)
	}
	return commonformat.Count(count, lang)
}

func localizedManager(manager *i18n.Manager) *i18n.Manager {
	if manager != nil {
		return manager
	}
	manager, _ = i18n.CachedDefaultManager()
	return manager
}
