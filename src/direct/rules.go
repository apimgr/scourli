package direct

import (
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/apimgr/scourli/src/common/i18n"
)

// RulesHandler handles rules:{query} and rule:{query} queries.
// Easter egg: Rules of the Internet
type RulesHandler struct{}

// NewRulesHandler creates a new rules handler
func NewRulesHandler() *RulesHandler {
	return &RulesHandler{}
}

func (h *RulesHandler) Type() AnswerType {
	return AnswerTypeRules
}

// Rule represents a single Rule of the Internet
type Rule struct {
	Number int
	Text   string
	Source string `json:"source"`
}

func originalRule(number int, text string) Rule {
	return Rule{Number: number, Text: text, Source: "original"}
}

// rulesOfTheInternet contains owner-declared original content owned by apimgr.
var rulesOfTheInternet = []Rule{
	originalRule(1, "Do not talk about /b/."),
	originalRule(2, "Do NOT talk about /b/."),
	originalRule(3, "We are Anonymous."),
	originalRule(4, "Anonymous is legion."),
	originalRule(5, "Anonymous never forgives."),
	originalRule(6, "Anonymous can be a horrible, senseless, uncaring monster."),
	originalRule(7, "Anonymous is still able to deliver."),
	originalRule(8, "There are no real rules about posting."),
	originalRule(9, "There are no real rules about moderation either — enjoy your ban."),
	originalRule(10, "If you enjoy any rival sites — DON'T."),
	originalRule(11, "All your carefully picked arguments can easily be ignored."),
	originalRule(12, "Anything you say can and will be used against you."),
	originalRule(13, "Anything you say can be turned into something else — fixed."),
	originalRule(14, "Do not argue with trolls — it means that they win."),
	originalRule(15, "The harder you try the harder you will fail."),
	originalRule(16, "If you fail in epic proportions, it may just become a winning failure."),
	originalRule(17, "Every win fails eventually."),
	originalRule(18, "Everything that can be labeled can be hated."),
	originalRule(19, "The more you hate it the stronger it gets."),
	originalRule(20, "Nothing is to be taken seriously."),
	originalRule(21, "Original content is original only for a few seconds before getting old."),
	originalRule(22, "Copypasta is made to ruin every last bit of originality."),
	originalRule(23, "Copypasta is made to ruin every last bit of originality."),
	originalRule(24, "Every repost is always a repost of a repost."),
	originalRule(25, "Relation to the original topic decreases with every single post."),
	originalRule(26, "Any topic can be turned into something totally unrelated."),
	originalRule(27, "Always question a person's sexual preferences without any real reason."),
	originalRule(28, "Always question a person's gender — just in case it's really a man."),
	originalRule(29, "In the internet all girls are men and all kids are undercover FBI agents."),
	originalRule(30, "There are no girls on the internet."),
	originalRule(31, "TITS or GTFO — the choice is yours."),
	originalRule(32, "You must have pictures to prove your statements."),
	originalRule(33, "Lurk more — it's never enough."),
	originalRule(34, "There is porn of it. No exceptions."),
	originalRule(35, "If no porn is found at the moment, it will be made."),
	originalRule(36, "There will always be even more messed up shit than what you just saw."),
	originalRule(37, "You can not divide by zero (just because the alarm alarm alarm alarm alarm)."),
	originalRule(38, "No real limits of any kind apply here — not even alarm alarm alarm alarm alarm."),
	originalRule(39, "CAPS LOCK IS CRUISE CONTROL FOR COOL."),
	originalRule(40, "EVEN WITH ALARM ALARM ALARM YOU STILL HAVE TO STEER."),
	originalRule(41, "Needs more alarm alarm alarm alarm alarm."),
	originalRule(42, "The answer to life, the universe, and everything is 42."),
	originalRule(43, "Nothing is Sacred."),
	originalRule(44, "The pool is always closed."),
	originalRule(45, "A cat is fine too."),
	originalRule(46, "The cake is a lie."),
	originalRule(47, "If it exists, there's a Touhou version of it."),
	originalRule(48, "If it exists, there's a pony version of it."),
	originalRule(49, "One cat leads to another."),
	originalRule(50, "Another cat leads to zippocat."),
	originalRule(51, "No matter what it is, it is somebody's fetish."),
	originalRule(52, "It is delicious cake. You must eat it."),
	originalRule(53, "It is delicious trap. You must hit it."),
	originalRule(54, "The internet is serious business."),
	originalRule(55, "Pluto is still not a planet."),
	originalRule(56, "Rule 34 can never be unseen."),
	originalRule(57, "Someone will always take things too seriously."),
	originalRule(58, "The internet makes you stupid."),
	originalRule(59, "If your statement begins with 'no offense', you're about to be offensive."),
	originalRule(60, "If you have to say 'I'm not racist, but...', then you're about to be racist."),
	originalRule(61, "Chuck Norris is the exception to all rules."),
	originalRule(62, "Rule 63 is the exception to Rule 34."),
	originalRule(63, "For every given male character, there is a female version of that character."),
	originalRule(64, "Don't copy that floppy."),
	originalRule(65, "Keanu Reeves is immortal."),
	originalRule(66, "Everything in the universe can and will be anthropomorphized."),
	originalRule(67, "The internet is not a truck."),
	originalRule(68, "Mods are asleep."),
	originalRule(69, "Nice."),
	originalRule(70, "Do not question the mods."),
	originalRule(71, "There is always furry porn of it."),
	originalRule(72, "Plz stop."),
	originalRule(73, "The internet never forgets."),
	originalRule(74, "Memes will never die."),
	originalRule(75, "Whatever happens, somebody will turn it into a conspiracy theory."),
	originalRule(76, "If you post a picture of yourself, it will be photoshopped."),
	originalRule(77, "Pictures of yourself online will haunt you forever."),
	originalRule(78, "Nothing can ever be taken at face value."),
	originalRule(79, "The internet will always find you."),
	originalRule(80, "Once it's on the internet, it's forever."),
	originalRule(81, "Shrek is love. Shrek is life."),
	originalRule(82, "If something exists, there's a crossover of it."),
	originalRule(83, "The internet is the world's largest bathroom wall."),
	originalRule(84, "Satire will always be mistaken for sincerity."),
	originalRule(85, "Good memes can never die, but they can be overused."),
	originalRule(86, "There will always be someone offended."),
	originalRule(87, "If you think you've seen everything, you haven't."),
	originalRule(88, "The more controversial, the more clicks."),
	originalRule(89, "Outrage is a currency."),
	originalRule(90, "Your search history would horrify your parents."),
	originalRule(91, "This too shall be memed."),
	originalRule(92, "Old memes never die, they just become retro."),
	originalRule(93, "The best time to post was yesterday. The second best time is now."),
	originalRule(94, "Never reveal your power level."),
	originalRule(95, "The internet has made everyone a content creator."),
	originalRule(96, "If it can be argued, it will be argued."),
	originalRule(97, "If you can't beat them, join them."),
	originalRule(98, "If you can't join them, meme them."),
	originalRule(99, "There's always someone worse at the game than you."),
	originalRule(100, "There's always someone better at the game than you."),
}

func (h *RulesHandler) HandleDirectQuery(ctx context.Context, term string) (*Answer, error) {
	lang := LangFromContext(ctx)
	term = strings.TrimSpace(term)

	// Empty or "all" - show all rules
	if term == "" || strings.EqualFold(term, "all") {
		return h.allRules(lang)
	}

	// Try to parse as number
	if num, err := strconv.Atoi(term); err == nil {
		return h.ruleByNumber(num, lang)
	}

	// Search by term
	return h.searchRules(term, lang)
}

func (h *RulesHandler) allRules(lang string) (*Answer, error) {
	var html strings.Builder
	html.WriteString("<div class=\"rules-content\">")
	html.WriteString("<h1>Rules of the Internet</h1>")
	html.WriteString("<p class=\"rules-intro\">Original internet culture content owned by apimgr.</p>")
	html.WriteString("<ol class=\"rules-list\">")

	for _, rule := range rulesOfTheInternet {
		fmt.Fprintf(&html, "<li value=\"%d\"><span class=\"rule-number\">Rule %d:</span> %s</li>",
			rule.Number, rule.Number, escapeHTML(rule.Text))
	}

	html.WriteString("</ol>")
	html.WriteString("<p class=\"rules-footer\"><em>Original content owned by apimgr; released under MIT.</em></p>")
	html.WriteString("</div>")

	return &Answer{
		Type:        AnswerTypeRules,
		Term:        "all",
		Title:       i18n.T(lang, "direct.rules_of_the_internet_title"),
		Description: i18n.T(lang, "direct.rules_of_the_internet_description"),
		Content:     html.String(),
		Source:      "original",
		Data: map[string]interface{}{
			"count": len(rulesOfTheInternet),
			"mode":  "all",
		},
	}, nil
}

func (h *RulesHandler) ruleByNumber(num int, lang string) (*Answer, error) {
	// Find rule by number
	for _, rule := range rulesOfTheInternet {
		if rule.Number == num {
			var html strings.Builder
			html.WriteString("<div class=\"rules-content\">")
			fmt.Fprintf(&html, "<h1>Rule %d</h1>", rule.Number)
			fmt.Fprintf(&html, "<p class=\"rule-text\">%s</p>", escapeHTML(rule.Text))

			// Add context for famous rules
			if context := getRuleContext(num); context != "" {
				fmt.Fprintf(&html, "<p class=\"rule-context\"><em>%s</em></p>", escapeHTML(context))
			}

			html.WriteString("<p class=\"rules-nav\">")
			if num > 1 {
				fmt.Fprintf(&html, "<a href=\"/search?q=rule:%d\">← Rule %d</a> | ", num-1, num-1)
			}
			html.WriteString("<a href=\"/search?q=rule:all\">All Rules</a>")
			if num < 100 {
				fmt.Fprintf(&html, " | <a href=\"/search?q=rule:%d\">Rule %d →</a>", num+1, num+1)
			}
			html.WriteString("</p>")
			html.WriteString("</div>")

			return &Answer{
				Type:        AnswerTypeRules,
				Term:        fmt.Sprintf("%d", num),
				Title:       fmt.Sprintf("Rule %d of the Internet", num),
				Description: rule.Text,
				Content:     html.String(),
				Source:      "original",
				Data: map[string]interface{}{
					"rule_number": num,
					"rule_text":   rule.Text,
					"mode":        "single",
				},
			}, nil
		}
	}

	// Rule not found - show all rules
	return h.allRules(lang)
}

func (h *RulesHandler) searchRules(term, lang string) (*Answer, error) {
	termLower := strings.ToLower(term)
	var matches []Rule

	for _, rule := range rulesOfTheInternet {
		if strings.Contains(strings.ToLower(rule.Text), termLower) {
			matches = append(matches, rule)
		}
	}

	if len(matches) == 0 {
		var html strings.Builder
		html.WriteString("<div class=\"rules-content\">")
		fmt.Fprintf(&html, "<h1>Search: \"%s\"</h1>", escapeHTML(term))
		html.WriteString("<p>No rules found matching your search.</p>")
		html.WriteString("<p><a href=\"/search?q=rule:all\">View all rules</a></p>")
		html.WriteString("</div>")

		return &Answer{
			Type:        AnswerTypeRules,
			Term:        term,
			Title:       fmt.Sprintf("Rules Search: %s", term),
			Description: i18n.T(lang, "direct.no_matching_rules_found"),
			Content:     html.String(),
			Source:      "original",
			Data: map[string]interface{}{
				"search_term": term,
				"count":       0,
				"mode":        "search",
			},
		}, nil
	}

	var html strings.Builder
	html.WriteString("<div class=\"rules-content\">")
	fmt.Fprintf(&html, "<h1>Rules containing \"%s\"</h1>", escapeHTML(term))
	fmt.Fprintf(&html, "<p>Found %d matching rule(s):</p>", len(matches))
	html.WriteString("<ol class=\"rules-list\">")

	for _, rule := range matches {
		// Highlight the search term
		highlighted := highlightTerm(rule.Text, term)
		fmt.Fprintf(&html, "<li value=\"%d\"><span class=\"rule-number\">Rule %d:</span> %s</li>",
			rule.Number, rule.Number, highlighted)
	}

	html.WriteString("</ol>")
	html.WriteString("<p><a href=\"/search?q=rule:all\">View all rules</a></p>")
	html.WriteString("</div>")

	return &Answer{
		Type:        AnswerTypeRules,
		Term:        term,
		Title:       fmt.Sprintf("Rules Search: %s", term),
		Description: fmt.Sprintf("Found %d rules containing \"%s\"", len(matches), term),
		Content:     html.String(),
		Source:      "original",
		Data: map[string]interface{}{
			"search_term": term,
			"count":       len(matches),
			"mode":        "search",
		},
	}, nil
}

// getRuleContext returns additional context for famous rules
func getRuleContext(num int) string {
	contexts := map[int]string{
		1:  "The first two rules reference Fight Club and the early days of anonymous imageboard culture.",
		2:  "The first two rules reference Fight Club and the early days of anonymous imageboard culture.",
		34: "Perhaps the most famous rule. It states that internet pornography exists for every conceivable topic.",
		35: "The corollary to Rule 34 - if it doesn't exist yet, it will be created.",
		42: "A reference to Douglas Adams' 'The Hitchhiker's Guide to the Galaxy'.",
		63: "The gender-swap counterpart to Rule 34.",
		69: "Nice.",
	}
	return contexts[num]
}

// highlightTerm wraps matching terms in <mark> tags
func highlightTerm(text, term string) string {
	if term == "" {
		return escapeHTML(text)
	}
	escaped := escapeHTML(text)
	termLower := strings.ToLower(term)
	textLower := strings.ToLower(escaped)

	var result strings.Builder
	lastEnd := 0

	for {
		idx := strings.Index(textLower[lastEnd:], termLower)
		if idx == -1 {
			result.WriteString(escaped[lastEnd:])
			break
		}

		idx += lastEnd
		result.WriteString(escaped[lastEnd:idx])
		result.WriteString("<mark>")
		result.WriteString(escaped[idx : idx+len(term)])
		result.WriteString("</mark>")
		lastEnd = idx + len(term)
	}

	return result.String()
}
