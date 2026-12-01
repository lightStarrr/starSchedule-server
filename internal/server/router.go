// Package server 负责路由装配与 HTTP 服务生命周期。
package server

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/starschedule/server/internal/aiproxy"
	"github.com/starschedule/server/internal/config"
	"github.com/starschedule/server/internal/handler"
	"github.com/starschedule/server/internal/metrics"
	"github.com/starschedule/server/internal/middleware"
	"github.com/starschedule/server/internal/webui"
)

func NewRouter(d *handler.Deps, cfg *config.Config) *gin.Engine {
	if !cfg.IsDev() {
		gin.SetMode(gin.ReleaseMode)
	}
	r := gin.New()
	r.Use(
		middleware.RequestID(),
		middleware.ServerTime(),
		middleware.AccessLog(d.Logger),
		middleware.Recovery(d.Logger),
		metrics.Middleware(),
	)
	if len(cfg.CORSOrigins) > 0 {
		r.Use(middleware.CORS(cfg.CORSOrigins))
	}

	r.GET("/healthz", d.Healthz)
	r.GET("/readyz", d.Readyz)
	r.GET("/version", d.VersionInfo)
	if cfg.MetricsEnabled {
		r.GET("/metrics", metrics.Handler())
	}
	webui.Register(r, "/admin")

	registerLimit := middleware.RateLimit(d.Redis, middleware.LimitRule{
		Name:   "register",
		Window: time.Hour,
		Limit: func(c *gin.Context) int {
			return d.Settings.Get(c.Request.Context()).RegisterPerIPHour
		},
		Key: middleware.ClientIPKey,
	})
	launchLimit := middleware.RateLimit(d.Redis, middleware.LimitRule{
		Name:   "launch",
		Window: time.Minute,
		Limit:  func(c *gin.Context) int { return 120 },
		Key:    middleware.DeviceKey,
	})
	readLimit := middleware.RateLimit(d.Redis, middleware.LimitRule{
		Name:   "read",
		Window: time.Minute,
		Limit:  func(c *gin.Context) int { return 120 },
		Key:    middleware.DeviceKey,
	})
	adminLoginLimit := middleware.RateLimit(d.Redis, middleware.LimitRule{
		Name:   "admin_login",
		Window: time.Minute,
		Limit:  func(c *gin.Context) int { return 5 },
		Key:    middleware.ClientIPKey,
	})

	// 请求体上限：普通接口保持 1 MiB，仅对话与试跑放宽到 20 MiB 以承载 Base64 图片。
	defaultBodyLimit := middleware.BodyLimit(1 << 20)
	chatBodyLimit := middleware.BodyLimit(aiproxy.MaxChatBodyBytes)
	v1 := r.Group("/api/v1")

	// 设备侧
	v1.POST("/devices/register", defaultBodyLimit, registerLimit, d.RegisterDevice)

	device := v1.Group("", middleware.DeviceAuth(d.Device))
	device.GET("/devices/me", defaultBodyLimit, readLimit, d.Me)
	device.POST("/launches", defaultBodyLimit, launchLimit, d.ReportLaunch)
	device.GET("/ai/models", defaultBodyLimit, readLimit, d.AIModels)
	device.GET("/ai/config", defaultBodyLimit, readLimit, d.AIConfig)
	device.GET("/ai/usage", defaultBodyLimit, readLimit, d.AIUsage)
	device.POST("/ai/chat/completions", chatBodyLimit, d.AIChat)

	// 管理端
	admin := v1.Group("/admin")
	admin.POST("/login", defaultBodyLimit, adminLoginLimit, d.AdminLogin)

	authed := admin.Group("", middleware.AdminAuth(d.JWT), middleware.CSRFGuard(cfg.CORSOrigins...))
	authed.POST("/logout", defaultBodyLimit, d.AdminLogout)
	authed.GET("/me", defaultBodyLimit, d.AdminMe)

	authed.GET("/devices", defaultBodyLimit, d.AdminListDevices)
	authed.GET("/devices/:id", defaultBodyLimit, d.AdminDeviceDetail)
	authed.POST("/devices/:id/ban", defaultBodyLimit, d.AdminSetDeviceBan)

	authed.GET("/stats/overview", defaultBodyLimit, d.AdminStatsOverview)
	authed.GET("/stats/trend", defaultBodyLimit, d.AdminStatsTrend)
	authed.GET("/stats/distribution", defaultBodyLimit, d.AdminStatsDistribution)

	authed.GET("/ai/providers", defaultBodyLimit, d.AdminListProviders)
	authed.POST("/ai/providers", defaultBodyLimit, d.AdminCreateProvider)
	authed.PATCH("/ai/providers/:id", defaultBodyLimit, d.AdminUpdateProvider)
	authed.DELETE("/ai/providers/:id", defaultBodyLimit, d.AdminDeleteProvider)
	authed.POST("/ai/providers/:id/test", defaultBodyLimit, d.AdminTestProvider)
	authed.POST("/ai/providers/:id/sync-models", defaultBodyLimit, d.AdminSyncModels)

	authed.GET("/ai/models", defaultBodyLimit, d.AdminListModels)
	authed.GET("/ai/catalog", defaultBodyLimit, d.AdminCatalog)
	authed.POST("/ai/models", defaultBodyLimit, d.AdminCreateModel)
	authed.PATCH("/ai/models/:id", defaultBodyLimit, d.AdminUpdateModel)
	authed.POST("/ai/models/:id/detect-reasoning", defaultBodyLimit, d.AdminDetectReasoning)
	authed.POST("/ai/models/:id/detect-vision", defaultBodyLimit, d.AdminDetectVision)
	authed.PUT("/ai/models/default", defaultBodyLimit, d.AdminSetDefaultModel)
	authed.PUT("/ai/models/availability", defaultBodyLimit, d.AdminSetModelAvailability)
	authed.POST("/ai/models/bulk-delete", defaultBodyLimit, d.AdminBulkDeleteModels)
	authed.DELETE("/ai/models/:id", defaultBodyLimit, d.AdminDeleteModel)
	authed.GET("/ai/active", defaultBodyLimit, d.AdminGetActive)
	authed.POST("/ai/playground", chatBodyLimit, d.AIPlayground)
	authed.GET("/ai/requests", defaultBodyLimit, d.AdminListAIRequests)
	authed.GET("/ai/usage", defaultBodyLimit, d.AdminAIUsage)

	authed.GET("/settings", defaultBodyLimit, d.AdminGetSettings)
	authed.PUT("/settings", defaultBodyLimit, d.AdminUpdateSettings)
	authed.GET("/audit", defaultBodyLimit, d.AdminAuditLogs)

	r.NoRoute(func(c *gin.Context) {
		c.JSON(http.StatusNotFound, gin.H{"error": gin.H{
			"code": "NOT_FOUND", "message": "接口不存在", "request_id": c.GetString("request_id"),
		}})
	})

	return r
}
