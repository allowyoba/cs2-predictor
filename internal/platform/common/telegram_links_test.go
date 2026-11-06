package common

import "testing"

func TestTelegramMessageURL(t *testing.T) {
	message, topic, zero := int64(42), int64(17), int64(0)
	for _, tc := range []struct {
		chat           int64
		message, topic *int64
		want           string
	}{
		{-1001234567890, &message, nil, "https://t.me/c/1234567890/42"},
		{-1001234567890, &message, &topic, "https://t.me/c/1234567890/17/42"},
		{-1001234567890, nil, nil, ""}, {-1001234567890, &zero, nil, ""},
		{-12345, &message, nil, ""}, {42, &message, nil, ""},
	} {
		if got := TelegramMessageURL(tc.chat, tc.message, tc.topic); got != tc.want {
			t.Fatalf("link=%q want=%q", got, tc.want)
		}
	}
}
