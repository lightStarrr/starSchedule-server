package handler

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/starschedule/server/internal/aiproxy"
	"github.com/starschedule/server/internal/model"
)

func TestDetectVisionCapability(t *testing.T) {
	cases := []struct {
		name       string
		visionCode int
		visionBody string
		baseCode   int
		baseBody   string
		want       string
	}{
		{
			name:       "支持识图",
			visionCode: http.StatusOK,
			visionBody: `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`,
			want:       "supported",
		},
		{
			name:       "拒绝图片但基线可用",
			visionCode: http.StatusBadRequest,
			baseCode:   http.StatusOK,
			baseBody:   `{"choices":[{"index":0,"message":{"role":"assistant","content":"ok"}}]}`,
			want:       "none",
		},
		{
			name:       "基线也不可用保持unknown",
			visionCode: http.StatusBadRequest,
			baseCode:   http.StatusBadRequest,
			want:       "unknown",
		},
		{
			name:       "限流不误判为不支持",
			visionCode: http.StatusTooManyRequests,
			want:       "unknown",
		},
		{
			name:       "无效成功响应保持unknown",
			visionCode: http.StatusOK,
			visionBody: `{"error":"broken"}`,
			want:       "unknown",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Messages []aiproxy.Message `json:"messages"`
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				hasImage := len(req.Messages) > 0 && len(req.Messages[0].Parts) > 0
				if hasImage {
					w.WriteHeader(tc.visionCode)
					_, _ = io.WriteString(w, tc.visionBody)
					return
				}
				w.WriteHeader(tc.baseCode)
				_, _ = io.WriteString(w, tc.baseBody)
			}))
			defer server.Close()

			d := &Deps{AI: aiproxy.NewClient(), Logger: slog.New(slog.NewTextHandler(io.Discard, nil))}
			got := d.detectVision(context.Background(), &model.ProviderModel{ModelID: "vision-test"}, server.URL, "test")
			if got != tc.want {
				t.Fatalf("detectVision = %q，期望 %q", got, tc.want)
			}
		})
	}
}
