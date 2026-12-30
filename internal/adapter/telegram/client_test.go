package telegram

import (
	"context"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/common"
)

// The request path is exactly /bot<token>/<method>, and the success
// envelope's "result" is returned.
func TestCall_Success(t *testing.T) {
	var gotPath string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42}}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "secret-token"}, server.Client())
	result, err := client.Call(context.Background(), "sendMessage", map[string]any{"chat_id": -1, "text": "hello"})
	if err != nil {
		t.Fatal(err)
	}
	if gotPath != "/botsecret-token/sendMessage" {
		t.Fatalf("path = %q, want /botsecret-token/sendMessage", gotPath)
	}
	if !strings.Contains(string(result), `"message_id":42`) {
		t.Fatalf("result = %s", result)
	}
}

// SendPhoto must upload the image bytes as a multipart file (not,
// say, a base64 string field or a URL) with the chat id and caption
// alongside it — the one thing that made a JSON-only Call unsuitable for
// this endpoint in the first place.
func TestSendPhoto_UploadsTheImageAsAMultipartFile(t *testing.T) {
	var gotPath, gotContentType string
	var gotForm *multipart.Form
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotContentType = r.Header.Get("Content-Type")
		if err := r.ParseMultipartForm(10 << 20); err != nil {
			t.Fatalf("ParseMultipartForm: %v", err)
		}
		gotForm = r.MultipartForm
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":7}}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "secret-token"}, server.Client())
	imgData := []byte("fake-png-bytes")
	topicID := int64(55)
	if err := client.SendPhoto(silentDelivery(context.Background(), -100), -100, "chart.png", imgData, "My caption", &topicID); err != nil {
		t.Fatal(err)
	}
	if gotPath != "/botsecret-token/sendPhoto" {
		t.Fatalf("path = %q, want /botsecret-token/sendPhoto", gotPath)
	}
	if !strings.HasPrefix(gotContentType, "multipart/form-data") {
		t.Fatalf("Content-Type = %q, want multipart/form-data", gotContentType)
	}
	if got := gotForm.Value["chat_id"]; len(got) != 1 || got[0] != "-100" {
		t.Fatalf("chat_id field = %v, want [-100]", got)
	}
	if got := gotForm.Value["caption"]; len(got) != 1 || got[0] != "My caption" {
		t.Fatalf("caption field = %v, want [My caption]", got)
	}
	if got := gotForm.Value["message_thread_id"]; len(got) != 1 || got[0] != "55" {
		t.Fatalf("message_thread_id field = %v, want [55]", got)
	}
	if got := gotForm.Value["disable_notification"]; len(got) != 1 || got[0] != "true" {
		t.Fatal("missing silent photo delivery")
	}
	files := gotForm.File["photo"]
	if len(files) != 1 {
		t.Fatalf("expected exactly one uploaded photo file, got %d", len(files))
	}
	f, err := files[0].Open()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	uploaded, err := io.ReadAll(f)
	if err != nil {
		t.Fatal(err)
	}
	if string(uploaded) != string(imgData) {
		t.Fatalf("uploaded photo bytes = %q, want %q", uploaded, imgData)
	}
}

func TestSendPhoto_SurfacesAnAPIErrorOnFailure(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "secret-token"}, server.Client())
	err := client.SendPhoto(context.Background(), -100, "chart.png", []byte("x"), "", nil)
	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "chat not found") {
		t.Fatalf("error = %v, want it to mention 'chat not found'", err)
	}
}

// Ground truth: a transport-level failure (HTTP 500, no body) never exposes
// the configured token in the resulting error message.
func TestCall_TransportErrorNeverExposesToken(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "very-secret-token"}, server.Client())
	_, err := client.Call(context.Background(), "sendMessage", map[string]any{})
	if err == nil {
		t.Fatal("expected an error")
	}
	if strings.Contains(err.Error(), "very-secret-token") {
		t.Fatalf("error message leaked the token: %v", err)
	}
}

func TestAPIError_TopicAndReplyDetection(t *testing.T) {
	topicErr := &APIError{Message: "telegram sendPoll failed: Bad Request: message thread not found"}
	if !topicErr.IsTopicUnavailable() {
		t.Error("expected topic-unavailable detection")
	}
	replyErr := &APIError{Message: "telegram sendMessage failed: Bad Request: message to be replied not found"}
	if !replyErr.IsReplyUnavailable() {
		t.Error("expected reply-unavailable detection")
	}
}

// Ground truth: a 429 is retried automatically, honoring retry_after, and
// succeeds once Telegram stops rate-limiting.
func TestCall_RetriesOn429ThenSucceeds(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 1","parameters":{"retry_after":1}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()

	budget := &retryBudget{}
	client := NewClient(Config{SharedPacing: budget, BaseURL: server.URL, Token: "t"}, server.Client())
	var slept []time.Duration
	client.sleep = func(_ context.Context, d time.Duration) error { slept = append(slept, d); return nil }

	result, err := client.Call(context.Background(), "sendMessage", map[string]any{"chat_id": int64(42)})
	if err != nil {
		t.Fatal(err)
	}
	if budget.calls != 2 || budget.dest != 42 || budget.cooldown != time.Second {
		t.Fatal("unaccounted retry")
	}
	if attempts != 2 {
		t.Fatalf("attempts = %d, want 2", attempts)
	}
	if len(slept) != 1 || slept[0] != time.Second {
		t.Fatalf("slept = %v, want [1s]", slept)
	}
	if !strings.Contains(string(result), `"message_id":1`) {
		t.Fatalf("result = %s", result)
	}
}

func TestCall_DefersQueuedDeliveryForTelegramRetryAfter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":90}}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	client.sleep = func(context.Context, time.Duration) error {
		t.Fatal("queued delivery must return without sleeping")
		return nil
	}

	for _, method := range []string{"sendMessage", "getChatMember", "getChatAdministrators"} {
		start := time.Now()
		_, err := client.Call(common.WithQueuedDelivery(context.Background()), method, map[string]any{"chat_id": -1})
		var deferred *common.DeferredError
		if !errors.As(err, &deferred) || !deferred.HoldRecipient {
			t.Fatalf("%s: expected a recipient hold, got %v", method, err)
		}
		if deferred.Until.Before(start.Add(90*time.Second)) || deferred.Until.After(time.Now().Add(90*time.Second)) {
			t.Fatalf("%s: unexpected retry time: %v", method, deferred.Until)
		}
	}
}

// A 429 that never clears gives up after maxRetryAttempts rather than
// retrying forever.
func TestCall_GivesUpAfterMaxRetriesOn429(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":1}}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	client.sleep = func(context.Context, time.Duration) error { return nil }

	_, err := client.Call(context.Background(), "sendMessage", map[string]any{})
	if err == nil {
		t.Fatal("expected an error after exhausting retries")
	}
	if attempts != maxRetryAttempts+1 {
		t.Fatalf("attempts = %d, want %d", attempts, maxRetryAttempts+1)
	}
}

// A non-429 failure (e.g. a validation error) must never be retried.
func TestCall_DoesNotRetryNon429Errors(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	client.sleep = func(context.Context, time.Duration) error {
		t.Fatal("should not sleep/retry for a non-429 error")
		return nil
	}

	if _, err := client.Call(context.Background(), "sendMessage", map[string]any{}); err == nil {
		t.Fatal("expected an error")
	}
	if attempts != 1 {
		t.Fatalf("attempts = %d, want 1 (no retry)", attempts)
	}
}

func TestCall_RejectsExcessiveRetryAfterWithoutEarlyRetry(t *testing.T) {
	attempts := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		attempts++
		if attempts == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"description":"Too Many Requests","parameters":{"retry_after":3600}}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true,"result":{}}`))
	}))
	defer server.Close()

	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	var slept time.Duration
	client.sleep = func(_ context.Context, d time.Duration) error { slept = d; return nil }

	_, err := client.Call(context.Background(), "sendMessage", map[string]any{})
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.RetryAfter != 3600 || attempts != 1 || slept != 0 {
		t.Fatal("retried before Telegram allowed it")
	}
}

// A stalled connection must not hang a request-handling path forever: Call
// applies its own deadline rather than trusting every caller to have set
// one (this bot is webhook-driven, so nothing here is a long-poll call that
// would legitimately need longer).
func TestCall_AppliesItsOwnTimeoutToAStalledRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Long enough to outlast the test's shrunk timeout below, short
		// enough not to hang the suite if this regresses.
		time.Sleep(200 * time.Millisecond)
	}))
	defer server.Close()

	original := doCallTimeout
	doCallTimeout = 20 * time.Millisecond
	t.Cleanup(func() { doCallTimeout = original })

	client := NewClient(Config{BaseURL: server.URL, Token: "t"}, server.Client())
	start := time.Now()
	_, err := client.Call(context.Background(), "sendMessage", map[string]any{})
	if err == nil {
		t.Fatal("expected the stalled request to time out")
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Call took %v, want it bounded by doCallTimeout (with retries)", elapsed)
	}
}

func TestGetMeReadsBotFullInfoUsername(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"ok":true,"result":{"id":42,"is_bot":true,"first_name":"Predictor","username":"predictor_bot","active_usernames":["predictor_bot"],"has_topic_sidebar":false}}`)
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "test-token"}, server.Client())
	me, err := client.GetMe(context.Background())
	if err != nil || me.Username == nil || *me.Username != "predictor_bot" {
		t.Fatalf("getMe: %+v, %v", me, err)
	}
}

func TestCall_MembershipReadsShareGlobalButNotChatMessageBudget(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	client := NewClient(Config{
		BaseURL: server.URL, Token: "test",
		GlobalMessagesPerSecond: .001, PerChatMessagesPerSecond: .001,
	}, server.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	call := func(method string, id int64) error {
		_, err := client.Call(ctx, method, map[string]any{"chat_id": id})
		return err
	}
	methods := []string{"getChatMember", "sendPoll", "getChatAdministrators"}
	for i := range globalBurst {
		method := methods[min(i, len(methods)-1)]
		if err := call(method, -1); err != nil {
			t.Fatalf("%s blocked by an unrelated call: %v", method, err)
		}
	}
	if err := call("getChatMember", -2); err == nil {
		t.Fatal("membership check bypassed the global request limit")
	}
}

func TestCall_MembershipReadsDoNotDelayMediaOrQueuedMessages(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
	}))
	defer server.Close()
	client := NewClient(Config{
		BaseURL: server.URL, Token: "test",
		GlobalMessagesPerSecond: 1000, PerChatMessagesPerSecond: .001,
	}, server.Client())
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, method := range []string{"getChatMember", "getChatAdministrators"} {
		if _, err := client.Call(common.WithQueuedDelivery(ctx), method, map[string]any{"chat_id": -2}); err != nil {
			t.Fatal(err)
		}
	}
	if len(client.limiter.perChat) != 0 {
		t.Fatal("membership checks consumed chat message tokens")
	}
	if err := client.SendPhoto(ctx, -2, "card.png", []byte("image"), "card", nil); err != nil {
		t.Fatalf("membership checks delayed a photo: %v", err)
	}
	for _, method := range []string{"sendPoll", "editMessageText", "deleteMessage", "unknownMethod"} {
		if _, err := client.Call(common.WithQueuedDelivery(ctx), method, map[string]any{"chat_id": -2}); err == nil {
			t.Fatalf("%s skipped the per-chat limit", method)
		}
	}
}

type retryBudget struct {
	calls    int
	cooldown time.Duration
	dest     int64
}

func (b *retryBudget) Reserve(_ context.Context, dest int64, _ time.Duration, _ time.Duration, _ int) (time.Duration, error) {
	b.calls++
	b.dest = dest
	return 0, nil
}
func (b *retryBudget) Cooldown(_ context.Context, _ int64, duration time.Duration) error {
	b.cooldown = duration
	return nil
}

func TestLocalCooldownSurvivesNewJob(t *testing.T) {
	calls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		if calls == 1 {
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":3600}}`))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "fixture", GlobalMessagesPerSecond: 100, PerChatMessagesPerSecond: 100}, server.Client())
	now := time.Now()
	client.limiter.now = func() time.Time { return now }
	payload := map[string]any{"chat_id": int64(42)}
	if _, err := client.Call(context.Background(), "sendPoll", payload); !deliveryRefused(err) {
		t.Fatal("missing explicit refusal")
	}
	client.limiter.hold(42, time.Second)
	now = now.Add(40 * time.Minute)
	if _, err := client.Call(context.Background(), "sendMessage", map[string]any{"chat_id": int64(43)}); err != nil {
		t.Fatal(err)
	}
	_, err := client.Call(common.WithQueuedDelivery(context.Background()), "sendPoll", payload)
	var deferred *common.DeferredError
	if !errors.As(err, &deferred) || !deferred.HoldRecipient || calls != 2 || client.limiter.remaining(42) != 20*time.Minute {
		t.Fatal("cooldown lost between jobs")
	}
	now = now.Add(20 * time.Minute)
	if _, err := client.Call(context.Background(), "sendPoll", payload); err != nil || calls != 3 {
		t.Fatal("cooldown did not expire")
	}
	client.limiter.hold(0, time.Minute)
	if client.limiter.remaining(43) != time.Minute {
		t.Fatal("bot-wide cooldown ignored")
	}
}

func TestPollCancelledAfterExplicitRefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"ok":false,"error_code":429,"parameters":{"retry_after":1}}`))
	}))
	defer server.Close()
	client := NewClient(Config{BaseURL: server.URL, Token: "fixture"}, server.Client())
	client.sleep = func(context.Context, time.Duration) error { return context.Canceled }
	_, err := client.Call(context.Background(), "sendPoll", map[string]any{})
	if !errors.Is(err, context.Canceled) || !deliveryRefused(err) {
		t.Fatal("lost definite refusal")
	}
}
