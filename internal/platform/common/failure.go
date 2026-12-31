package common

import (
	"context"
	"errors"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// OperationalFailure emits a bounded category without request details.
func OperationalFailure(err error) string {
	var api interface{ TelegramStatus() int }
	var network net.Error
	var database interface{ SQLState() string }
	switch {
	case err == nil:
		return ""
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "timeout"
	case errors.As(err, &api):
		if code := api.TelegramStatus(); code >= 400 && code <= 599 {
			return "telegram_" + strconv.Itoa(code)
		}
		return "telegram"
	case errors.As(err, &database):
		return "database"
	case errors.As(err, &network):
		return "network"
	default:
		return FailureCategory(err.Error())
	}
}

var safeStatus = regexp.MustCompile(`^(?:telegram_|http_)[45][0-9]{2}$`)
var httpStatus = regexp.MustCompile(`(?i)\bhttp(?:/[12](?:\.[01])?)?[ :]+([45][0-9]{2})\b`)

// Also filter legacy failures at read time. Never interpolate arbitrary stored text.
func FailureCategory(detail string) string {
	text := strings.ToLower(strings.TrimSpace(detail))
	switch text {
	case "", "canceled", "timeout", "network", "database", "telegram", "other", "missing_poll_updates", "survey_unconfirmed", "poll_unconfirmed", "unsupported", "discarded", "unavailable", "expired":
		return text
	case "webhook allowed_updates must include poll and poll_answer":
		return "missing_poll_updates"
	case "original poll or topic is unavailable", "destination user is unreachable", "destination chat is inactive", "odds destination inactive":
		return "unavailable"
	case "digest disabled or superseded", "standings disabled or superseded", "tournament reference mismatch", "odds poll no longer open", "odds match changed", "poll reminder is no longer applicable", "poll reply no longer eligible",
		"setup confirmation expired", "setup permission revoked", "setup destination changed":
		return "expired"
	case "context canceled":
		return "canceled"
	case "context deadline exceeded":
		return "timeout"
	}
	if safeStatus.MatchString(text) {
		return text
	}
	if code := httpStatus.FindStringSubmatch(text); len(code) == 2 {
		return "http_" + code[1]
	}
	if strings.Contains(text, "timeout") || strings.Contains(text, "deadline exceeded") {
		return "timeout"
	}
	if strings.Contains(text, "connection refused") || strings.Contains(text, "connection reset") {
		return "network"
	}
	return "other"
}
