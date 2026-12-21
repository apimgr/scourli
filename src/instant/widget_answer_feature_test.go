package instant

import (
	"strings"
	"testing"
	"time"

	"github.com/apimgr/scourli/src/common/i18n"
	"github.com/apimgr/scourli/src/widget"
)

func TestWidgetAnswerRenderersShowAvailableIdeaDetails(t *testing.T) {
	change := 5.0
	coin := &widget.CryptoData{Coins: []widget.CoinData{{Name: "Bitcoin", Symbol: "BTC", Currency: "USD", Price: 100, Change24h: change, MarketCap: 2_000_000_000, Volume24h: 500_000_000, Chart: []float64{90, 100, 95}}, {Name: "Ethereum", Symbol: "ETH", Currency: "USD", Amount: 0.5, Price: 100, Change24h: change, Chart: []float64{80, 100, 90}}, {Name: "Litecoin", Symbol: "LTC", Currency: "EUR", Price: 20, MarketCap: 2_000_000, Volume24h: 30, Chart: []float64{19, 20}}}}
	_, crypto, _, _, ok := renderCrypto("en", coin)
	if !ok || !strings.Contains(crypto, "Market cap: "+i18n.FormatCurrency(2_000_000_000, "USD", "en")) || !strings.Contains(crypto, "24h volume: "+i18n.FormatCurrency(500_000_000, "USD", "en")) || !strings.Contains(crypto, i18n.FormatCurrency(100, "USD", "en")) || !strings.Contains(crypto, "("+i18n.FormatCurrency(5, "USD", "en")+")") || !strings.Contains(crypto, i18n.FormatNumber(0.5, "en")+" ETH: "+i18n.FormatCurrency(50, "USD", "en")) || !strings.Contains(crypto, "("+i18n.FormatCurrency(2.5, "USD", "en")+")") || !strings.Contains(crypto, `class="crypto-price-chart"`) || !strings.Contains(crypto, "Market cap: "+i18n.FormatCurrency(2_000_000, "EUR", "en")) || !strings.Contains(crypto, "24h volume: "+i18n.FormatCurrency(30, "EUR", "en")) {
		t.Fatalf("crypto answer omitted available market data: %q", crypto)
	}

	stocks := &widget.StocksData{Symbols: []widget.StockQuote{{Symbol: "ACME", Price: 10, Open: 9, High: 12, Low: 8, Volume: 12345, Chart: []float64{8, 10, 9}}}}
	_, stock, _, _, ok := renderStocks("en", stocks)
	if !ok || !strings.Contains(stock, "Open: "+i18n.FormatNumber(9, "en")) || !strings.Contains(stock, "High: "+i18n.FormatNumber(12, "en")) || !strings.Contains(stock, "Low: "+i18n.FormatNumber(8, "en")) || !strings.Contains(stock, "Volume: "+i18n.FormatNumber(12345, "en")) || !strings.Contains(stock, `class="stock-price-chart"`) {
		t.Fatalf("stock answer omitted available quote details: %q", stock)
	}

	start := time.Date(2026, time.January, 2, 15, 4, 0, 0, time.UTC).Format(time.RFC3339)
	sports := &widget.SportsData{Games: []widget.GameData{{League: "League", Status: widget.GameStatusScheduled, StartTime: start}}}
	_, game, _, _, ok := renderSports("en", sports)
	if !ok || !strings.Contains(game, "January 02, 2026 at 15:04:00 UTC") {
		t.Fatalf("sports answer omitted scheduled start time: %q", game)
	}

	nutrition := &widget.NutritionData{Name: "Apple", ServingSizes: []widget.ServingSize{{Description: "1 medium", Calories: 95}}}
	_, facts, _, _, ok := renderNutrition("en", nutrition)
	if !ok || !strings.Contains(facts, "Serving option: 1 medium ("+i18n.FormatNumber(95, "en")+" kcal)") {
		t.Fatalf("nutrition answer omitted available serving size: %q", facts)
	}
}

func TestFormatCurrencyDisplayUsesLocaleAndCurrency(t *testing.T) {
	for _, tt := range []struct {
		value    float64
		currency string
		lang     string
	}{{12.5, "USD", "en"}, {12.5, "EUR", "de"}, {12.5, "GBP", "fr"}} {
		want := i18n.FormatCurrency(tt.value, tt.currency, tt.lang)
		if got := formatCurrencyDisplay(tt.value, tt.currency, tt.lang); got != want {
			t.Errorf("formatCurrencyDisplay(%v, %s, %s) = %q, want %q", tt.value, tt.currency, tt.lang, got, want)
		}
	}
}

func TestTranslationAnswerHasCopyControl(t *testing.T) {
	data := &widget.TranslateData{SourceText: "hello", TranslatedText: `hola "amigo"`, Provider: "fixture"}
	_, content, _, _, ok := renderTranslate("en", data)
	if !ok || !strings.Contains(content, `data-copy="hola &quot;amigo&quot;"`) || !strings.Contains(content, "translation-result") || !strings.Contains(content, `<button type="button" class="copy-btn"`) {
		t.Fatalf("translation answer omitted safe copy control: %s", content)
	}
}
