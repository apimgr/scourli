package i18n

import (
	"strings"

	"golang.org/x/text/currency"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
	"golang.org/x/text/number"
)

func numberPrinter(lang string) *message.Printer {
	return message.NewPrinter(language.Make(strings.TrimSpace(lang)))
}

// FormatNumber formats a decimal number using the locale's CLDR conventions.
func FormatNumber(value float64, lang string) string {
	return numberPrinter(lang).Sprintf("%v", number.Decimal(value, number.Scale(2)))
}

// FormatDecimal formats a number with the requested fractional precision.
func FormatDecimal(value float64, lang string, precision int) string {
	return numberPrinter(lang).Sprintf("%.*f", precision, value)
}

// FormatPercent formats a ratio as a percentage; 0.455 is rendered as 45.5%.
func FormatPercent(ratio float64, lang string) string {
	return numberPrinter(lang).Sprintf("%v", number.Percent(ratio, number.Scale(1)))
}

// FormatCurrency formats an amount using its ISO 4217 currency code and locale.
func FormatCurrency(amount float64, code, lang string) string {
	unit, err := currency.ParseISO(strings.ToUpper(strings.TrimSpace(code)))
	if err != nil {
		return FormatNumber(amount, lang) + " " + strings.ToUpper(strings.TrimSpace(code))
	}
	return numberPrinter(lang).Sprintf("%v", currency.Symbol(unit.Amount(amount)))
}
