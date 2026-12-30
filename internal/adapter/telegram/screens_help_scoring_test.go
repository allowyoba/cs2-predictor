package telegram

import (
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestRulesReflectSelectedChatAndNeverAssumeAPrivateMode(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	h := &UpdateHandler{Texts: texts}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		for _, mode := range []competition.PointsMode{"", competition.PointsCurrent, competition.PointsSeries, competition.PointsDistance, competition.PointsExact} {
			t.Run(string(locale)+"/"+string(mode), func(t *testing.T) {
				s := chat.Settings{ChatID: common.ChatID{Value: -7}, Locale: locale, PointsMode: mode}
				got := h.scoringRules(s)
				if mode == "" {
					mode = competition.PointsCurrent
				}
				want := texts.Get("rules.chat_scoring", locale, h.pointsModeLabel(mode, locale))
				key := "rules." + string(mode)
				if !strings.Contains(got, want) || !strings.Contains(got, texts.Get(key, locale)) || strings.Contains(got, "rules.") {
					t.Fatal("missing selected rule")
				}
				series := mode == competition.PointsSeries
				if strings.Contains(got, "5 / 3 / 1 / 0") != series || strings.Contains(got, "BO1 — 1") == series {
					t.Fatal("unexpected scoring scale")
				}
				s.ExactTiebreak = true
				tie := texts.Get("rules.tiebreak", locale)
				if strings.Contains(got, tie) || !strings.Contains(h.scoringRules(s), tie) {
					t.Fatal("wrong tie rule")
				}
			})
		}
		got := h.scoringRules(chat.Settings{ChatID: common.ChatID{Value: 42}, Locale: locale})
		if !strings.Contains(got, "BO1 — 1") || !strings.Contains(got, "5 / 3 / 1 / 0") || strings.Contains(got, texts.Get("rules.chat_scoring", locale, "")) {
			t.Fatal("generic help assumed a group")
		}
	}
}
