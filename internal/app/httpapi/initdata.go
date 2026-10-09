package httpapi

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/platform/common"
)

// Telegram Mini App authentication trusts only the signed launch data. WebView requests
// can be forged, so the user ID must come from that payload.
//
// Verify Telegram's HMAC-SHA256 over the sorted query fields, excluding hash and joined
// with newlines. Derive the signing key with HMAC-SHA256("WebAppData", token).
//
// Use a constant-time comparison and bound auth_date so a copied launch can't be reused
// indefinitely.

// ErrInitDataInvalid is returned for anything that fails the check, with no
// detail about which part: a caller probing the difference between "bad
// signature" and "expired" learns something it should not.
var ErrInitDataInvalid = errors.New("invalid init data")

// InitDataUser is the person Telegram says opened the app.
type InitDataUser struct {
	LanguageCode string `json:"language_code"`
	ID           int64  `json:"id"`
	FirstName    string `json:"first_name"`
	LastName     string `json:"last_name"`
	Username     string `json:"username"`
	PhotoURL     string `json:"photo_url"`
}

// InitDataMaxAge bounds how long one launch stays usable. Long enough that
// a slow phone on a stadium network still works, short enough that copied
// initData is worthless by the time it is pasted anywhere.
const InitDataMaxAge = 24 * time.Hour

// VerifyInitData checks Telegram's signature over raw and returns the user
// it names. now is passed in rather than read from the clock so the
// freshness window is testable.
func VerifyInitData(raw, botToken string, now time.Time) (InitDataUser, error) {
	if raw == "" || botToken == "" {
		return InitDataUser{}, ErrInitDataInvalid
	}
	values, err := url.ParseQuery(raw)
	if err != nil {
		return InitDataUser{}, ErrInitDataInvalid
	}
	providedHash := values.Get("hash")
	if providedHash == "" {
		return InitDataUser{}, ErrInitDataInvalid
	}

	// Everything except hash, sorted, "key=value" joined by newlines —
	// Telegram's own definition of the string that was signed.
	pairs := make([]string, 0, len(values))
	for key, list := range values {
		if key == "hash" || len(list) == 0 {
			continue
		}
		pairs = append(pairs, key+"="+list[0])
	}
	sort.Strings(pairs)

	secret := hmac.New(sha256.New, []byte("WebAppData"))
	secret.Write([]byte(botToken))
	mac := hmac.New(sha256.New, secret.Sum(nil))
	mac.Write([]byte(strings.Join(pairs, "\n")))
	expected := mac.Sum(nil)

	decoded, err := hex.DecodeString(providedHash)
	if err != nil || !hmac.Equal(decoded, expected) {
		return InitDataUser{}, ErrInitDataInvalid
	}

	authDate, err := strconv.ParseInt(values.Get("auth_date"), 10, 64)
	if err != nil {
		return InitDataUser{}, ErrInitDataInvalid
	}
	age := now.Sub(time.Unix(authDate, 0))
	// Both directions: a launch from the future is a clock somebody else
	// controls, which isn't a launch this bot should accept either.
	if age > InitDataMaxAge || age < -InitDataMaxAge {
		return InitDataUser{}, ErrInitDataInvalid
	}

	var user InitDataUser
	if err := json.Unmarshal([]byte(values.Get("user")), &user); err != nil || user.ID == 0 {
		return InitDataUser{}, ErrInitDataInvalid
	}
	return user, nil
}

// initDataFromRequest reads the launch parameters a Mini App sends. The
// header is the documented transport; the query string is accepted too,
// because Telegram hands the page its initData in the URL fragment and a
// client that forwards it verbatim is doing the ordinary thing.
func initDataFromRequest(header, query string) string {
	if header != "" {
		return strings.TrimPrefix(header, "tma ")
	}
	return query
}

// authenticatedUser is what a verified launch resolves to.
type authenticatedUser struct {
	ID      common.UserID
	Profile InitDataUser
	Locale  common.LocaleCode
}

// describeForLog renders the user for a log line without repeating
// anything Telegram would consider personal beyond the id the bot already
// stores everywhere.
func (u authenticatedUser) describeForLog() string {
	return fmt.Sprintf("user %d", u.ID.Value)
}
