package httpapi

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type approvalSettings struct {
	value string
	err   error
}

func (s *approvalSettings) BotSetting(context.Context, common.BotSettingKey) (string, error) {
	return s.value, s.err
}
func (s *approvalSettings) SetBotSetting(_ context.Context, _ common.BotSettingKey, value string, _ common.UserID) error {
	s.value = value
	return s.err
}

func TestMiniAppApprovalDefaultOffAndReversible(t *testing.T) {
	for _, status := range []chat.MiniAppStatus{"", chat.MiniAppPending, chat.MiniAppDenied, chat.MiniAppGranted} {
		access := &stubAccess{access: map[int64]chat.MiniAppStatus{42: status}}
		deps := miniAppTestDeps(access, &stubMiniAppStats{})
		settings := &approvalSettings{}
		deps.BotSettings = settings
		got, operator, err := miniAppStatus(context.Background(), deps, common.UserID{Value: 42})
		if err != nil || operator || got != chat.MiniAppGranted {
			t.Fatalf("default: %s %v %v", got, operator, err)
		}
		settings.value = "true"
		got, _, err = miniAppStatus(context.Background(), deps, common.UserID{Value: 42})
		if err != nil || got != status {
			t.Fatalf("enabled: %s want %s (%v)", got, status, err)
		}
		settings.value = "false"
		got, _, err = miniAppStatus(context.Background(), deps, common.UserID{Value: 42})
		if err != nil || got != chat.MiniAppGranted {
			t.Fatal("disabled policy did not reopen access")
		}
	}
}
func TestMiniAppApprovalDisabledDoesNotCreateRequests(t *testing.T) {
	access := &stubAccess{}
	deps := miniAppTestDeps(access, &stubMiniAppStats{})
	deps.BotSettings = nil
	req := miniAppRequest(t, "/api/miniapp/v1/me/access", signInitData(t, `{"id":42,"first_name":"A"}`, time.Now()))
	req.Method = http.MethodPost
	rec := httptest.NewRecorder()
	accessHandler(deps).ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || len(access.requested) != 0 {
		t.Fatalf("status=%d requests=%v", rec.Code, access.requested)
	}
}
func TestMiniAppApprovalReadFailureDeniesData(t *testing.T) {
	deps := miniAppTestDeps(&stubAccess{}, &stubMiniAppStats{})
	deps.BotSettings = &approvalSettings{err: errors.New("database unavailable")}
	req := miniAppRequest(t, "/api/miniapp/v1/me/dashboard", signInitData(t, `{"id":42,"first_name":"A"}`, time.Now()))
	rec := httptest.NewRecorder()
	dashboardHandler(deps, nil).ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("failed open: %d", rec.Code)
	}
}

func TestMiniAppApprovalDisabledStillRequiresTelegramSignature(t *testing.T) {
	deps := miniAppTestDeps(&stubAccess{access: map[int64]chat.MiniAppStatus{42: chat.MiniAppDenied}}, &stubMiniAppStats{})
	deps.BotSettings = nil
	handler := dashboardHandler(deps, nil)
	for _, tc := range []struct {
		data string
		want int
	}{
		{"", http.StatusUnauthorized},
		{signInitData(t, `{"id":42,"first_name":"A"}`, time.Now()), http.StatusOK},
	} {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, miniAppRequest(t, "/api/miniapp/v1/me/dashboard", tc.data))
		if rec.Code != tc.want {
			t.Fatalf("status=%d want=%d body=%s", rec.Code, tc.want, rec.Body.String())
		}
	}
}
