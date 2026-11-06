package common

import "fmt"

// TelegramMessageURL links to a supergroup message; basic groups have no
// supported private message link. Topic is the original poll's thread.
func TelegramMessageURL(chatID int64, messageID, topicID *int64) string {
	if chatID > -1000000000001 || chatID < -1997852516352 || messageID == nil || *messageID <= 0 {
		return ""
	}
	channelID := -chatID - 1000000000000
	if topicID != nil && *topicID > 0 {
		return fmt.Sprintf("https://t.me/c/%d/%d/%d", channelID, *topicID, *messageID)
	}
	return fmt.Sprintf("https://t.me/c/%d/%d", channelID, *messageID)
}
