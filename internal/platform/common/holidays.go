package common

import "time"

const HolidayGreetingEvent = "telegram.holiday-greeting"

// HolidayOn uses the chat's local calendar date.
func HolidayOn(local time.Time) ChatNotificationKind {
	switch {
	case local.Month() == time.January && local.Day() == 1:
		return ChatHolidayNewYear
	case local.Month() == time.January && local.Day() == 7:
		return ChatHolidayChristmas
	case local.Month() == time.May && local.Day() == 9:
		return ChatHolidayVictoryDay
	default:
		return ""
	}
}

type HolidayGreeting struct {
	ChatID int64                `json:"chatId"`
	Kind   ChatNotificationKind `json:"kind"`
	Date   string               `json:"date"`
}
