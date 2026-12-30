package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func (d duelPanel) label(item scoring.DuelSummary) string {
	switch item.Scope {
	case scoring.DuelDay:
		return d.txt("day") + " · " + item.Start.In(chat.ZoneOrDefault(item.Zone)).Format("02.01")
	case scoring.DuelEvent:
		return item.Event
	default:
		return d.txt("picks")
	}
}

func (d duelPanel) names(item scoring.DuelSummary) (string, string) {
	host, guest := item.HostName, item.GuestName
	if host == "" {
		host = d.txt("host")
	}
	if guest == "" {
		guest = d.txt("guest")
	}
	return truncate(host, 24), truncate(guest, 24)
}

func (d duelPanel) detail(ctx context.Context, group chat.Settings, id common.RequestID, page int) error {
	duel, err := d.repo.Duel(ctx, id, d.user, d.Clock.Now())
	if err != nil {
		return err
	}
	if duel.Chat != group.ChatID {
		return scoring.ErrDuelUnavailable
	}
	const size = 4
	if page*size >= len(duel.Matches) {
		page = 0
	}
	header := bold(escapeHTML(truncate(d.label(duel.DuelSummary), 60))) + " · " + escapeHTML(truncate(group.Title, 38))
	lines := []string{header}
	rows := [][]InlineButton{}
	if duel.Guest.Value == 0 {
		invite, actions := d.invite(duel)
		lines = append(lines, invite)
		rows = append(rows, actions...)
	} else {
		lines = append(lines, d.summary(duel))
	}
	zone := chat.ZoneOrDefault(duel.Zone)
	lines = append(lines, "", italic(escapeHTML(zone.String())))
	for _, m := range duel.Matches[page*size : min((page+1)*size, len(duel.Matches))] {
		line, link := d.match(duel, m, zone)
		lines = append(lines, line)
		if link != nil {
			rows = append(rows, []InlineButton{*link})
		}
	}
	route := "vs:view:" + id.String()
	rows = d.pagination(rows, page, (page+1)*size < len(duel.Matches), func(n int) string { return fmt.Sprintf("%s:%d", route, n) })
	rows = append(rows, []InlineButton{button(d.Texts.Get("day.refresh", d.locale), fmt.Sprintf("%s:%d", route, page)), d.backButton(d.locale, duelHome(group.ChatID, d.history))})
	text := strings.Join(lines, "\n")
	if page == 0 && duel.Score().Played > 0 {
		ctx = d.card(ctx, duel, text)
	}
	return d.show(ctx, text, rows)
}

func (d duelPanel) invite(duel scoring.Duel) (string, [][]InlineButton) {
	until := duel.Expires.In(chat.ZoneOrDefault(duel.Zone)).Format("02.01 15:04")
	info := d.txt("until", until, len(duel.Matches)) + "\n" + d.txt("rules")
	token := duel.ID.String()
	if d.user != duel.Host {
		host, _ := d.names(duel.DuelSummary)
		return d.txt("challenge", escapeHTML(host)) + "\n" + info, [][]InlineButton{{button(d.txt("accept"), "duel:accept:"+token)}}
	}
	rows := [][]InlineButton{}
	if d.BotUsername != "" {
		link := "https://t.me/" + d.BotUsername + "?start=duel_" + token
		info += "\n" + d.txt("share") + "\n" + code(escapeHTML(link))
		rows = append(rows, []InlineButton{{Text: d.txt("copy"), CopyText: &CopyTextButton{Text: link}}})
	}
	rows = append(rows, []InlineButton{button(d.txt("revoke"), "duel:revoke:"+token)})
	return info, rows
}

func (d duelPanel) summary(duel scoring.Duel) string {
	score := duel.Score()
	host, guest := d.names(duel.DuelSummary)
	result := d.txt("active")
	if duel.Finished {
		switch {
		case score.Played == 0:
			result = d.txt("void")
		case score.HostPoints == score.GuestPoints:
			result = d.txt("draw")
		case score.HostPoints > score.GuestPoints:
			result = d.txt("won", escapeHTML(host))
		default:
			result = d.txt("won", escapeHTML(guest))
		}
	}
	return bold(escapeHTML(host)+"  "+fmt.Sprintf("%d — %d", score.HostPoints, score.GuestPoints)+"  "+escapeHTML(guest)) +
		"\n" + result + " · " + d.txt("count", score.Played, len(duel.Matches), score.HostVotes, score.GuestVotes)
}

func (d duelPanel) match(duel scoring.Duel, m scoring.DuelMatch, zone *time.Location) (string, *InlineButton) {
	teams := truncate(m.First, 20) + " — " + truncate(m.Second, 20)
	if !m.Closed && (m.MessageID == nil || !d.Clock.Now().Before(m.ClosesAt)) {
		return escapeHTML(teams) + " · " + d.txt("waiting"), nil
	}
	label := m.ClosesAt.In(zone).Format("02.01 15:04") + " · " + teams
	line := escapeHTML(label)
	if !m.Closed {
		if link := common.TelegramMessageURL(duel.Chat.Value, m.MessageID, m.TopicID); link != "" {
			b := urlButton(label, link)
			return line, &b
		}
		return line, nil
	}
	if duel.Guest.Value == 0 {
		return line, nil
	}
	pick := func(s *competition.MatchScore) string {
		if s == nil {
			return "—"
		}
		return s.String()
	}
	line += "\n" + d.txt("predictions", code(pick(m.Host)), code(pick(m.Guest)))
	if m.Actual != nil {
		line += " · " + d.txt("result", code(m.Actual.String()), m.HostPoints, m.GuestPoints)
		if m.Corrected {
			line += " · " + d.txt("corrected")
		}
	}
	return line, nil
}

func (d duelPanel) card(ctx context.Context, duel scoring.Duel, text string) context.Context {
	if d.Cards == nil {
		return ctx
	}
	s := rankingCard(d.Texts, d.locale, d.txt("title"), d.label(duel.DuelSummary), false)
	score := duel.Score()
	s.Detail = d.txt("card", score.Played)
	host, guest := d.names(duel.DuelSummary)
	a, b := matchcard.Entry{Name: host, Points: score.HostPoints, Rank: 1}, matchcard.Entry{Name: guest, Points: score.GuestPoints, Rank: 1}
	if b.Points > a.Points {
		a, b = b, a
	}
	if b.Points != a.Points {
		b.Rank = 2
	}
	s.Entries = []matchcard.Entry{a, b}
	return withCard(richContext(ctx, []any{richParagraph(text)}), d.Cards, duel.Chat, s)
}
