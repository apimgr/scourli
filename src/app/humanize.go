package app

import (
	"time"

	commonformat "github.com/apimgr/scourli/src/common/format"
	"github.com/apimgr/scourli/src/common/i18n"
)

func formatStartupUptime(value time.Duration) string {
	manager, err := i18n.CachedDefaultManager()
	if err != nil || manager == nil {
		return commonformat.Duration(value, "en", nil)
	}
	lang := manager.DefaultLanguage()
	return commonformat.Duration(value, lang, manager.PluralTranslator(lang))
}
