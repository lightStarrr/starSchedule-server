package server

import (
	"bytes"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/starschedule/server/internal/auth"
	"github.com/starschedule/server/internal/config"
	"github.com/starschedule/server/internal/handler"
	"github.com/starschedule/server/internal/service"
	"github.com/starschedule/server/internal/store/postgres"
	redisc "github.com/starschedule/server/internal/store/redis"
)

func TestRouterBodyLimitsForChatVsDefault(t *testing.T) {
	jwtMgr := auth.NewManager("test-device-secret-at-least-32-bytes", "test-admin-secret-at-least-32-bytes", time.Hour, time.Hour, 10*time.Minute)
	token, _, err := jwtMgr.IssueAdmin(uuid.New(), "admin", "admin")
	if err != nil {
		t.Fatal(err)
	}
	rd := redisc.New("127.0.0.1:1", "", 0)
	defer rd.Close()

	deps := &handler.Deps{
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		JWT:      jwtMgr,
		Redis:    rd,
		Settings: service.NewSettingsService(nil, rd, postgres.RuntimeSettings{RegisterPerIPHour: 60}),
	}
	r := NewRouter(deps, &config.Config{Env: "test"})

	// 1.5 MiB 畸形 JSON：普通路由应被 1 MiB BodyLimit 拦截返回 413，
	// 试跑/对话路由放宽至 20 MiB，能完整读取后再因语法错误返回 400。
	payload := []byte("{" + strings.Repeat(" ", (1<<20)+(512<<10)))

	reqDefault := httptest.NewRequest(http.MethodPost, "/api/v1/admin/ai/providers", bytes.NewReader(payload))
	reqDefault.Header.Set("Content-Type", "application/json")
	reqDefault.Header.Set("Authorization", "Bearer "+token)
	wDefault := httptest.NewRecorder()
	r.ServeHTTP(wDefault, reqDefault)
	if wDefault.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("普通路由超过 1 MiB 应返回 413，实际 %d: %s", wDefault.Code, wDefault.Body.String())
	}

	reqChat := httptest.NewRequest(http.MethodPost, "/api/v1/admin/ai/playground", bytes.NewReader(payload))
	reqChat.Header.Set("Content-Type", "application/json")
	reqChat.Header.Set("Authorization", "Bearer "+token)
	wChat := httptest.NewRecorder()
	r.ServeHTTP(wChat, reqChat)
	if wChat.Code != http.StatusBadRequest {
		t.Fatalf("试跑路由应允许 >1 MiB 请求体并通过到 BindJSON 报 400，实际 %d: %s", wChat.Code, wChat.Body.String())
	}
}
