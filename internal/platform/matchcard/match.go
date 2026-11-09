package matchcard

import (
	"cs2predictor/internal/domain/competition"
	"fmt"
	"time"
)

func MatchScene(match competition.Match, event competition.Event, zone *time.Location, english bool, first, second Logo) Scene {
	s := Scene{Kind: "match", Header: event.Name + " · " + string(event.Game), First: match.FirstTeam.Name, Second: match.SecondTeam.Name, Detail: match.Format.Label(), FirstLogo: first, SecondLogo: second, LogoVersion: first.Key + ":" + second.Key, English: english}
	if match.ScheduledAt != nil {
		s.Footer = match.ScheduledAt.In(zone).Format("02.01 · 15:04")
		_, offset := match.ScheduledAt.In(zone).Zone()
		sign := "+"
		if offset < 0 {
			sign = "-"
			offset = -offset
		}
		s.Detail += fmt.Sprintf(" · UTC%s%02d:%02d", sign, offset/3600, offset%3600/60)
	}
	if match.Score != nil && (match.Status == competition.MatchFinished || match.Status == competition.MatchForfeit) {
		s.Kind = "result"
		s.Score = fmt.Sprintf("%d : %d", match.Score.First, match.Score.Second)
		s.Footer = ""
		s.Detail = ""
		if match.Score.First > match.Score.Second {
			s.Winner = 1
		} else if match.Score.Second > match.Score.First {
			s.Winner = 2
		}
	}
	return s
}
