package telegram

import (
	"context"
	"encoding/json"
	"errors"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type HolidayPublisher struct {
	Client   *Client
	Chats    chat.Repository
	Switches common.NotifySwitchboard
	Texts    *Texts
	Clock    common.Clock
}

func (p *HolidayPublisher) Supports(kind string) bool { return kind == common.HolidayGreetingEvent }

func (p *HolidayPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.HolidayGreeting
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	key := holidayTextKey(n.Kind)
	if n.ChatID == 0 || key == "" {
		return errors.New("invalid holiday greeting")
	}
	id := common.ChatID{Value: n.ChatID}
	settings, err := deliveryChat(ctx, p.Chats, id)
	if err != nil || settings == nil || !settings.Active {
		return err
	}
	local := p.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone))
	if n.Date != local.Format("2006-01-02") || common.HolidayOn(local) != n.Kind {
		return nil // An outage must not turn yesterday's greeting into today's message.
	}
	if p.Switches == nil {
		return nil
	}
	on, err := p.Switches.NotifyEnabled(ctx, common.ScopeChat, n.ChatID, string(n.Kind))
	if err != nil || !on {
		return err
	}
	payload := map[string]any{"chat_id": n.ChatID, "text": p.Texts.Get(key, settings.Locale)}
	if settings.DefaultTopicID != nil {
		payload["message_thread_id"] = *settings.DefaultTopicID
	}
	return sendToChat(ctx, p.Client, p.Chats, payload)
}

func holidayTextKey(kind common.ChatNotificationKind) string {
	switch kind {
	case common.ChatHolidayNewYear:
		return "holiday.new_year"
	case common.ChatHolidayChristmas:
		return "holiday.christmas"
	case common.ChatHolidayVictoryDay:
		return "holiday.victory_day"
	default:
		return ""
	}
}
