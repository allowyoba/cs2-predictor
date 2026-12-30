package matchcard

import (
	"fmt"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

func MatchScene(match competition.Match, event competition.Event, zone *time.Location, english bool, first, second Logo) Scene {
	s := Scene{
		Kind: "match", Header: event.Name + " · " + string(event.Game), English: english,
		First: match.FirstTeam.Name, Second: match.SecondTeam.Name,
		FirstLogo: first, SecondLogo: second, LogoVersion: first.Key + ":" + second.Key,
	}
	if match.Format.Size > 0 {
		s.Series = match.Format.Label()
	}
	switch match.Status {
	case competition.MatchCancelled:
		return s.withStatus("Матч отменён", "Match cancelled")
	case competition.MatchPostponed:
		return s.withStatus("Матч перенесён", "Match postponed")
	case competition.MatchForfeit:
		s = s.withStatus("Технический результат", "Forfeit")
		// A tied aggregate cannot tell us which side was awarded the series.
		if match.Score != nil && match.Score.Outcome() != competition.OutcomeDraw {
			return s.WithScore(*match.Score)
		}
		return s
	case competition.MatchFinished:
		if match.Score == nil {
			return s.withStatus("Счёт уточняется", "Score pending")
		}
		return s.WithScore(*match.Score)
	}

	s.Detail = s.Series
	if match.ScheduledAt != nil {
		at := match.ScheduledAt.In(zone)
		s.Footer = at.Format("02.01 · 15:04")
		_, offset := at.Zone()
		sign := "+"
		if offset < 0 {
			sign = "-"
			offset = -offset
		}
		if s.Detail != "" {
			s.Detail += " · "
		}
		s.Detail += fmt.Sprintf("UTC%s%02d:%02d", sign, offset/3600, offset%3600/60)
	}
	return s
}

func (s Scene) withStatus(ru, en string) Scene {
	s.Kind, s.Score, s.StatusLabel = "result", "—", ru
	if s.English {
		s.StatusLabel = en
	}
	return s
}

func (s Scene) WithScore(score competition.MatchScore) Scene {
	s.Kind, s.Footer, s.Detail, s.Winner = "result", "", "", 0
	s.Score = fmt.Sprintf("%d : %d", score.First, score.Second)
	switch score.Outcome() {
	case competition.OutcomeFirst:
		s.Winner = 1
	case competition.OutcomeSecond:
		s.Winner = 2
	}
	return s
}
