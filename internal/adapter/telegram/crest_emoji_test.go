package telegram

import (
	"strings"
	"testing"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

func crestTeam(location string) *competition.Team {
	return &competition.Team{ID: common.NewTeamID(), Name: "Vitality", Location: location}
}

func TestCrestNameFallsBackToTheFlagWithoutAnEmoji(t *testing.T) {
	team := crestTeam("FR")
	for _, c := range []*CrestEmojis{nil, NewCrestEmojis()} {
		got := c.name(team, "Vitality", false)
		if got.Text != "🇫🇷 Vitality" || got.EmojiID != "" {
			t.Fatalf("got %+v", got)
		}
		if got.HTML() != "🇫🇷 Vitality" {
			t.Fatalf("html = %q", got.HTML())
		}
	}
}

func TestCrestNameUsesTheEmojiAndKeepsTheFlagAsPlaceholder(t *testing.T) {
	team := crestTeam("FR")
	crests := NewCrestEmojis()
	crests.Set(map[common.TeamID]string{team.ID: "5001"})

	got := crests.name(team, "Vit<ality>", false)

	if got.EmojiID != "5001" || got.Placeholder != "🇫🇷" || got.Text != "🇫🇷 Vit<ality>" {
		t.Fatalf("got %+v", got)
	}
	want := `<tg-emoji emoji-id="5001">🇫🇷</tg-emoji> Vit&lt;ality&gt;`
	if got.HTML() != want {
		t.Fatalf("html = %q, want %q", got.HTML(), want)
	}
}

func TestCrestNameWithoutACountryUsesANeutralPlaceholder(t *testing.T) {
	team := crestTeam("")
	crests := NewCrestEmojis()
	crests.Set(map[common.TeamID]string{team.ID: "7"})

	got := crests.name(team, "Aurora", false)

	if got.Placeholder != "🔹" || !strings.HasPrefix(got.Text, "🔹 ") {
		t.Fatalf("got %+v", got)
	}
}

func TestPollQuestionEntitiesPointAtThePlaceholdersInUTF16(t *testing.T) {
	a, b := crestTeam("FR"), crestTeam("RU")
	crests := NewCrestEmojis()
	crests.Set(map[common.TeamID]string{a.ID: "11", b.ID: "22"})
	first, second := crests.name(a, "Vitality", false), crests.name(b, "Aurora", false)

	question, entities := composePollQuestionEmoji(first, second, "2–1", "")

	if question != "🇫🇷 Vitality (2–1) · 🇷🇺 Aurora" {
		t.Fatalf("question = %q", question)
	}
	if len(entities) != 2 {
		t.Fatalf("entities = %+v", entities)
	}
	// A flag is two regional indicators, each two UTF-16 units.
	if entities[0].Offset != 0 || entities[0].Length != 4 || entities[0].CustomEmojiID != "11" || entities[0].Type != "custom_emoji" {
		t.Fatalf("first = %+v", entities[0])
	}
	// "🇫🇷 Vitality (2–1) · " is 4+1+8+1+5+3 = 22 UTF-16 units; the en dash is one.
	if entities[1].Offset != 22 || entities[1].Length != 4 || entities[1].CustomEmojiID != "22" {
		t.Fatalf("second = %+v", entities[1])
	}
}

func TestPollQuestionWithoutEmojiHasNoEntities(t *testing.T) {
	var crests *CrestEmojis
	question, entities := composePollQuestionEmoji(
		crests.name(crestTeam("DE"), "MOUZ", false), crests.name(crestTeam("RU"), "Spirit", false), "", "")
	if question != "🇩🇪 MOUZ · 🇷🇺 Spirit" || len(entities) != 0 {
		t.Fatalf("question = %q, entities = %+v", question, entities)
	}
}

func TestPollQuestionDropsAnEntityTheLimitCutsOff(t *testing.T) {
	a, b := crestTeam("FR"), crestTeam("RU")
	crests := NewCrestEmojis()
	crests.Set(map[common.TeamID]string{a.ID: "11", b.ID: "22"})
	long := strings.Repeat("x", telegramPollQuestionLimit)

	_, entities := composePollQuestionEmoji(crests.name(a, long, false), crests.name(b, "Aurora", false), "", "")

	if len(entities) != 1 || entities[0].CustomEmojiID != "11" {
		t.Fatalf("only the first crest fits: %+v", entities)
	}
}
